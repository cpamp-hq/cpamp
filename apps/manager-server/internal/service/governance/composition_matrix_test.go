package governance_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/application/quotaevaluation"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/governance"
)

func TestCompositionMatrixFullCapacity144RulesAndOverlapEffectivePolicy(t *testing.T) {
	ctx := context.Background()
	db, keys, _, nowMS := openGovernanceTestEnv(t)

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

	if _, err := db.Exec(`insert into settings (key, value, updated_at_ms) values ('fresh_usage_collection_started_at_ms', ?, 1)`, *nowMS-60_000); err != nil {
		t.Fatalf("seed collection start: %v", err)
	}

	reqID1, _ := identity.NewAPIKeyID()
	k1, _, err := keys.CreateNamed(ctx, string(reqID1), "Matrix 144 Key 1")
	if err != nil {
		t.Fatalf("CreateNamed k1: %v", err)
	}

	// 1. Persist Global config with IP / Endpoint / Schedule / Traffic that partially overlaps or is disjoint with policy ACLs.
	_, err = svc.UpdateGlobalConfig(ctx, governance.UpdateGlobalConfigRequest{
		GlobalTraffic: &resourcepolicy.GlobalTrafficSpec{
			GlobalRPM:             500,
			GlobalBurst:           500,
			MaxConcurrentRequests: 64,
			MaxRequestBodyBytes:   1_048_576,
		},
		GlobalAccess: &governance.GlobalAccessInput{
			IPAccess: &governance.IPAccessInput{
				Mode:  resourcepolicy.IPAccessAllowlist,
				CIDRs: []string{"10.0.0.0/8"},
			},
			EndpointAccess: &governance.EndpointAccessInput{
				Mode:      resourcepolicy.EndpointAccessAllowlist,
				Protocols: []string{"openai_chat", "openai_responses"},
			},
			ScheduleAccess: &governance.ScheduleAccessInput{
				Mode:     resourcepolicy.ScheduleAccessModeAllowlist,
				Timezone: "UTC",
				Windows:  []governance.ScheduleWindowInput{{Days: []int{int(time.Monday)}, StartMinute: 8 * 60, EndMinute: 12 * 60}},
			},
		},
	})
	if err != nil {
		t.Fatalf("UpdateGlobalConfig: %v", err)
	}

	// 2. Create 16-rule personal policy including:
	//    - Two overlapping same-metric/same-window Soft token rules on gpt-4o (limit 500 vs limit 1200)
	//    - Same-model Hard + Observed rules
	//    - Mix of fixed / rolling / lifetime / first_use windows
	//    - All 4 ACLs (with disjoint schedule vs global to prove service accepts valid independent configs)
	dur60s := int64(60_000)
	dur1d := int64(86_400_000)
	anchor := time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC).UnixMilli()
	personalRules := make([]governance.QuotaRuleInput, 0, resourcepolicy.MaxRulesV2)
	// Rule 0 & 1: overlapping Soft token rules on same model & same rolling window (500 vs 1200).
	personalRules = append(personalRules,
		governance.QuotaRuleInput{
			Metric:        resourcepolicy.MetricToken,
			Enforcement:   resourcepolicy.EnforcementSoft,
			Action:        resourcepolicy.ActionReject,
			Durability:    resourcepolicy.DurabilityNone,
			LimitValue:    500,
			ModelSelector: "gpt-4o",
			Window:        governance.WindowInput{Kind: resourcepolicy.WindowRolling, DurationMS: &dur60s},
		},
		governance.QuotaRuleInput{
			Metric:        resourcepolicy.MetricToken,
			Enforcement:   resourcepolicy.EnforcementSoft,
			Action:        resourcepolicy.ActionReject,
			Durability:    resourcepolicy.DurabilityNone,
			LimitValue:    1200,
			ModelSelector: "gpt-4o",
			Window:        governance.WindowInput{Kind: resourcepolicy.WindowRolling, DurationMS: &dur60s},
		},
		// Rule 2: Same model Observed rule (must NOT emit SoftHold).
		governance.QuotaRuleInput{
			Metric:        resourcepolicy.MetricToken,
			Enforcement:   resourcepolicy.EnforcementObserved,
			Action:        resourcepolicy.ActionNotify,
			Durability:    resourcepolicy.DurabilityNone,
			LimitValue:    100,
			ModelSelector: "gpt-4o",
			Window:        governance.WindowInput{Kind: resourcepolicy.WindowRolling, DurationMS: &dur60s},
		},
		// Rule 3: Same model Hard rule.
		governance.QuotaRuleInput{
			Metric:        resourcepolicy.MetricRequest,
			Enforcement:   resourcepolicy.EnforcementHard,
			Action:        resourcepolicy.ActionReject,
			Durability:    resourcepolicy.DurabilityCrashDurable,
			LimitValue:    20,
			ModelSelector: "gpt-4o",
			Window:        governance.WindowInput{Kind: resourcepolicy.WindowFixed, DurationMS: &dur1d, AnchorAtMS: &anchor},
		},
	)
	for i := len(personalRules); i < resourcepolicy.MaxRulesV2; i++ {
		durability := resourcepolicy.DurabilityRuntimeLocal
		win := governance.WindowInput{Kind: resourcepolicy.WindowLifetime}
		if i%2 == 0 {
			durability = resourcepolicy.DurabilityCrashDurable
			win = governance.WindowInput{Kind: resourcepolicy.WindowFirstUse, DurationMS: &dur1d}
		}
		personalRules = append(personalRules, governance.QuotaRuleInput{
			Metric:      resourcepolicy.MetricRequest,
			Enforcement: resourcepolicy.EnforcementHard,
			Action:      resourcepolicy.ActionReject,
			Durability:  durability,
			LimitValue:  int64(100 + i),
			Window:      win,
		})
	}

	pol, err := svc.CreatePolicy(ctx, governance.CreatePolicyRequest{
		Name:  "Matrix 16-Rule Policy",
		Rules: personalRules,
		Traffic: &governance.TrafficInput{
			RPM:                 120,
			Burst:               120,
			RPS:                 10,
			RPSBurst:            20,
			MaxConcurrent:       8,
			MaxRequestBodyBytes: 524_288,
			ModelLimits: []governance.ModelTrafficInput{
				{Model: "gpt-4o", RPM: 60, Burst: 60, MaxConcurrent: 4},
				{Model: "claude-sonnet-4", RPM: 40, Burst: 40, MaxConcurrent: 4},
			},
		},
		ModelAccess: &governance.ModelAccessInput{
			Mode:                 resourcepolicy.ModelAccessAllowlist,
			Models:               []string{"gpt-4o", "claude-sonnet-4"},
			DenyReservedPrefixes: true,
		},
		IPAccess: &governance.IPAccessInput{
			Mode:  resourcepolicy.IPAccessDenylist,
			CIDRs: []string{"10.99.0.0/16"},
		},
		EndpointAccess: &governance.EndpointAccessInput{
			Mode:      resourcepolicy.EndpointAccessAllowlist,
			Protocols: []string{"openai_chat"},
		},
		ScheduleAccess: &governance.ScheduleAccessInput{
			Mode:     resourcepolicy.ScheduleAccessModeAllowlist,
			Timezone: "UTC",
			Windows:  []governance.ScheduleWindowInput{{Days: []int{int(time.Monday)}, StartMinute: 13 * 60, EndMinute: 18 * 60}},
		},
	})
	if err != nil {
		t.Fatalf("CreatePolicy 16 rules: %v", err)
	}
	if len(pol.Rules) != resourcepolicy.MaxRulesV2 {
		t.Fatalf("created policy rules = %d, want %d", len(pol.Rules), resourcepolicy.MaxRulesV2)
	}
	if _, err := svc.BindKeyPolicy(ctx, string(k1.Key.ID), governance.BindKeyPolicyRequest{PolicyID: pol.ID}); err != nil {
		t.Fatalf("BindKeyPolicy: %v", err)
	}

	// 3. Create 8 shared pools x 16 rules = 128 pool rules and attach all 8 to k1 (144 total rules!).
	for p := range resourcepolicy.MaxPoolsPerKey {
		poolRules := make([]governance.QuotaRuleInput, 0, resourcepolicy.MaxPoolRules)
		// First rule in pool 0 is a Soft token rule on gpt-4o with limit 700 (exceeded by 800 seeded tokens).
		if p == 0 {
			poolRules = append(poolRules, governance.QuotaRuleInput{
				Metric:        resourcepolicy.MetricToken,
				Enforcement:   resourcepolicy.EnforcementSoft,
				Action:        resourcepolicy.ActionReject,
				Durability:    resourcepolicy.DurabilityNone,
				LimitValue:    700,
				ModelSelector: "gpt-4o",
				Window:        governance.WindowInput{Kind: resourcepolicy.WindowRolling, DurationMS: &dur60s},
			})
		}
		for len(poolRules) < resourcepolicy.MaxPoolRules {
			poolRules = append(poolRules, governance.QuotaRuleInput{
				Metric:      resourcepolicy.MetricRequest,
				Enforcement: resourcepolicy.EnforcementHard,
				Action:      resourcepolicy.ActionReject,
				Durability:  resourcepolicy.DurabilityCrashDurable,
				LimitValue:  int64(500 + p*20 + len(poolRules)),
				Window:      governance.WindowInput{Kind: resourcepolicy.WindowLifetime},
			})
		}
		pool, err := svc.CreatePool(ctx, governance.CreatePoolRequest{
			Name:  fmt.Sprintf("Matrix Pool %d", p+1),
			Rules: poolRules,
		})
		if err != nil {
			t.Fatalf("CreatePool #%d: %v", p+1, err)
		}
		if _, err := svc.AddPoolMember(ctx, string(pool.ID), string(k1.Key.ID)); err != nil {
			t.Fatalf("AddPoolMember #%d: %v", p+1, err)
		}
	}

	// 4. Seed 800 tokens of gpt-4o usage within the 60s rolling window:
	//    - Personal rule 0 (Soft 500) -> EXCEEDED (SoftHold emitted)
	//    - Personal rule 1 (Soft 1200) -> WITHIN LIMIT (no SoftHold, Remaining=400)
	//    - Personal rule 2 (Observed 100) -> EXCEEDED in observation only (NO SoftHold!)
	//    - Pool 0 rule 0 (Soft 700) -> EXCEEDED (Pool SoftHold emitted)
	ts := *nowMS - 5_000
	if _, err := db.Exec(`
		insert into usage_events(id, event_hash, timestamp_ms, timestamp, model, requested_model, total_tokens, failed, created_at_ms)
		values (1, 'cm-h1', ?, '2026-06-15T10:00:00Z', 'gpt-4o', 'gpt-4o', 800, 0, 1)
	`, ts); err != nil {
		t.Fatalf("insert usage_event: %v", err)
	}
	if _, err := db.Exec(`
		insert into gateway_usage_identity_projection_v1
		(usage_event_id, event_hash, evidence_timestamp_ms, api_key_state, api_key_id, credential_state, schema_version, projected_at_ms)
		values (1, 'cm-h1', ?, 'mapped', ?, 'unknown', 1, 1)
	`, ts, k1.Key.ID); err != nil {
		t.Fatalf("insert identity projection: %v", err)
	}
	if _, err := db.Exec(`update gateway_usage_identity_projection_state set status='ready', last_processed_event_id=1 where state_name='canonical_identity_v1'`); err != nil {
		t.Fatalf("update projection state: %v", err)
	}

	eff, err := svc.GetKeyEffectivePolicy(ctx, k1.Key.ID, *nowMS)
	if err != nil {
		t.Fatalf("GetKeyEffectivePolicy: %v", err)
	}
	if len(eff.QuotaRules) != resourcepolicy.MaxRulesV2 {
		t.Fatalf("eff.QuotaRules = %d, want %d", len(eff.QuotaRules), resourcepolicy.MaxRulesV2)
	}
	if len(eff.SharedPools) != resourcepolicy.MaxPoolsPerKey {
		t.Fatalf("eff.SharedPools = %d, want %d", len(eff.SharedPools), resourcepolicy.MaxPoolsPerKey)
	}
	totalPoolRules := 0
	for i, sp := range eff.SharedPools {
		if len(sp.QuotaRules) != resourcepolicy.MaxPoolRules {
			t.Fatalf("sharedPool[%d].QuotaRules = %d, want %d", i, len(sp.QuotaRules), resourcepolicy.MaxPoolRules)
		}
		totalPoolRules += len(sp.QuotaRules)
	}
	if len(eff.QuotaRules)+totalPoolRules != 144 {
		t.Fatalf("total projected rules = %d, want 144", len(eff.QuotaRules)+totalPoolRules)
	}

	// Verify overlapping personal Soft rules were evaluated independently without overwriting each other!
	if len(eff.SoftHolds) != 1 || eff.SoftHolds[0].RuleID != pol.Rules[0].ID || eff.SoftHolds[0].Used != 800 || eff.SoftHolds[0].Limit != 500 {
		t.Fatalf("personal SoftHolds = %+v, want only rule 0 (500 limit)", eff.SoftHolds)
	}
	if eff.QuotaRules[1].Used == nil || *eff.QuotaRules[1].Used != 800 || eff.QuotaRules[1].Remaining == nil || *eff.QuotaRules[1].Remaining != 400 {
		t.Fatalf("overlapping rule 1 (1200 limit) = used:%v rem:%v, want 800/400", eff.QuotaRules[1].Used, eff.QuotaRules[1].Remaining)
	}
	// Verify Pool 0 emitted its SoftHold independently of personal holds.
	foundPoolSoftHold := false
	for _, sp := range eff.SharedPools {
		if len(sp.SoftHolds) == 1 && sp.SoftHolds[0].Limit == 700 && sp.SoftHolds[0].Used == 800 {
			foundPoolSoftHold = true
		}
	}
	if !foundPoolSoftHold {
		t.Fatalf("expected pool 0 SoftHold (used=800, limit=700) in effective policy: %+v", eff.SharedPools)
	}
	if eff.Traffic == nil || len(eff.Traffic.ModelLimits) != 2 || eff.ModelAccess == nil || eff.IPAccess == nil || eff.EndpointAccess == nil || eff.ScheduleAccess == nil {
		t.Fatalf("expected all 4 ACLs and Traffic projected on effective policy: %+v", eff)
	}

	// 5. Cap boundary rejections:
	//    (a) 17th rule on policy rejected
	tooManyPolicyRules := append(append([]governance.QuotaRuleInput(nil), personalRules...), governance.QuotaRuleInput{
		Metric:      resourcepolicy.MetricRequest,
		Enforcement: resourcepolicy.EnforcementHard,
		Action:      resourcepolicy.ActionReject,
		Durability:  resourcepolicy.DurabilityRuntimeLocal,
		LimitValue:  10,
		Window:      governance.WindowInput{Kind: resourcepolicy.WindowLifetime},
	})
	if _, err := svc.CreatePolicy(ctx, governance.CreatePolicyRequest{
		Name:  "Too Many Rules Policy",
		Rules: tooManyPolicyRules,
	}); !errors.Is(err, governance.ErrInvalidInput) {
		t.Fatalf("17th policy rule err = %v, want ErrInvalidInput", err)
	}

	//    (b) 17th rule on pool rejected
	if _, err := svc.CreatePool(ctx, governance.CreatePoolRequest{
		Name:  "Too Many Pool Rules",
		Rules: tooManyPolicyRules,
	}); !errors.Is(err, governance.ErrInvalidInput) {
		t.Fatalf("17th pool rule err = %v, want ErrInvalidInput", err)
	}

	//    (c) 9th pool membership for same key rejected
	pool9, err := svc.CreatePool(ctx, governance.CreatePoolRequest{
		Name: "Matrix Pool 9",
		Rules: []governance.QuotaRuleInput{{
			Metric:      resourcepolicy.MetricRequest,
			Enforcement: resourcepolicy.EnforcementHard,
			Action:      resourcepolicy.ActionReject,
			Durability:  resourcepolicy.DurabilityRuntimeLocal,
			LimitValue:  10,
			Window:      governance.WindowInput{Kind: resourcepolicy.WindowLifetime},
		}},
	})
	if err != nil {
		t.Fatalf("CreatePool #9: %v", err)
	}
	if _, err := svc.AddPoolMember(ctx, string(pool9.ID), string(k1.Key.ID)); !errors.Is(err, governance.ErrPoolLimitExceeded) {
		t.Fatalf("9th pool membership err = %v, want ErrPoolLimitExceeded", err)
	}

	//    (d) Duplicate canonical model in Traffic.ModelLimits rejected
	if _, err := svc.CreatePolicy(ctx, governance.CreatePolicyRequest{
		Name: "Dup Model Traffic",
		Traffic: &governance.TrafficInput{
			ModelLimits: []governance.ModelTrafficInput{
				{Model: "gpt-4o", RPM: 10, Burst: 10},
				{Model: "models/GPT-4O", RPM: 20, Burst: 20},
			},
		},
	}); !errors.Is(err, governance.ErrInvalidInput) {
		t.Fatalf("duplicate canonical modelLimits err = %v, want ErrInvalidInput", err)
	}
}
