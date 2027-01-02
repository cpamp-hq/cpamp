package freshkeys_test

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/adapters/sqlite/policystore"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	repo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/freshkeys"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/security"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/freshkeys"
)

func TestCompositionMatrixBuildPolicySnapshotFullCapacityAndOverlap(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "matrix_snap.sqlite"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer db.Close()
	if err := sqlite.Migrate(db); err != nil {
		t.Fatalf("sqlite.Migrate: %v", err)
	}

	nowMS := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC).UnixMilli()
	protector, err := security.NewProtector([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("NewProtector: %v", err)
	}
	keySvc := freshkeys.New(
		repo.New(db),
		protector,
		freshkeys.WithClock(func() int64 { return nowMS }),
		freshkeys.WithFreshnessProbe(func(context.Context) freshkeys.UsageFreshnessSnapshot {
			return freshkeys.UsageFreshnessSnapshot{
				Present:              true,
				Phase:                "running",
				LastSuccessfulPollAt: nowMS,
				MaxFreshnessLagMS:    60_000,
			}
		}),
	)
	policies := policystore.New(db)

	setProjectionReady(t, db, 0)
	setMetaValue(t, db, "fresh_usage_collection_started_at_ms", fmt.Sprintf("%d", nowMS-60_000))

	reqID, _ := identity.NewAPIKeyID()
	createdKey, _, err := keySvc.CreateNamed(ctx, string(reqID), "Snapshot Matrix Key")
	if err != nil {
		t.Fatalf("CreateNamed: %v", err)
	}

	// Persist full Global config (all 4 access dimensions + traffic).
	if _, err := policies.UpdateGlobalConfig(ctx, resourcepolicy.GlobalGovernanceConfig{
		GlobalAccess: &resourcepolicy.GlobalAccessSpec{
			IPAccess: &resourcepolicy.IPAccessSpec{
				RuleID: resourcepolicy.RuleID("aa010000000000000000000000000001"),
				Mode:   resourcepolicy.IPAccessAllowlist,
				CIDRs:  []string{"10.0.0.0/8"},
			},
			EndpointAccess: &resourcepolicy.EndpointAccessSpec{
				RuleID:    resourcepolicy.RuleID("aa010000000000000000000000000002"),
				Mode:      resourcepolicy.EndpointAccessAllowlist,
				Protocols: []string{"openai_chat"},
			},
			ScheduleAccess: &resourcepolicy.ScheduleAccessSpec{
				RuleID:   resourcepolicy.RuleID("aa010000000000000000000000000003"),
				Mode:     resourcepolicy.ScheduleAccessModeAllowlist,
				Timezone: "UTC",
				Windows:  []resourcepolicy.ScheduleWindowSpec{{Days: []int{int(time.Monday)}, StartMinute: 8 * 60, EndMinute: 18 * 60}},
			},
		},
		GlobalTraffic: &resourcepolicy.GlobalTrafficSpec{
			GlobalRPM:           1000,
			GlobalBurst:         1000,
			MaxRequestBodyBytes: 2_097_152,
		},
		UpdatedAtMS: nowMS,
	}, nil, nowMS); err != nil {
		t.Fatalf("UpdateGlobalConfig: %v", err)
	}

	// Create 16-rule policy: 12 Hard + 2 overlapping Soft (limit 500 vs 1200) + 2 Observed (must be excluded from Ingress RequestQuota & SoftQuota).
	polID, err := resourcepolicy.ParsePolicyID("cc010000000000000000000000000001")
	if err != nil {
		t.Fatalf("ParsePolicyID: %v", err)
	}
	dur60s := int64(60_000)
	rules := make([]resourcepolicy.QuotaRule, 0, resourcepolicy.MaxRulesV2)
	for i := range 12 {
		rules = append(rules, resourcepolicy.QuotaRule{
			ID:          resourcepolicy.RuleID(fmt.Sprintf("cc02%028x", i+1)),
			Metric:      resourcepolicy.MetricRequest,
			Enforcement: resourcepolicy.EnforcementHard,
			Action:      resourcepolicy.ActionReject,
			Durability:  resourcepolicy.DurabilityCrashDurable,
			LimitValue:  int64(50 + i),
			Window:      resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowLifetime},
		})
	}
	softTightID := resourcepolicy.RuleID("cc02000000000000000000000000000d")
	softLooseID := resourcepolicy.RuleID("cc02000000000000000000000000000e")
	obs1ID := resourcepolicy.RuleID("cc02000000000000000000000000000f")
	obs2ID := resourcepolicy.RuleID("cc020000000000000000000000000010")
	rules = append(rules,
		resourcepolicy.QuotaRule{
			ID:            softTightID,
			Metric:        resourcepolicy.MetricToken,
			Enforcement:   resourcepolicy.EnforcementSoft,
			Action:        resourcepolicy.ActionReject,
			Durability:    resourcepolicy.DurabilityNone,
			LimitValue:    500,
			ModelSelector: "gpt-4o",
			Window:        resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: &dur60s},
		},
		resourcepolicy.QuotaRule{
			ID:            softLooseID,
			Metric:        resourcepolicy.MetricToken,
			Enforcement:   resourcepolicy.EnforcementSoft,
			Action:        resourcepolicy.ActionReject,
			Durability:    resourcepolicy.DurabilityNone,
			LimitValue:    1200,
			ModelSelector: "gpt-4o",
			Window:        resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: &dur60s},
		},
		resourcepolicy.QuotaRule{
			ID:            obs1ID,
			Metric:        resourcepolicy.MetricRequest,
			Enforcement:   resourcepolicy.EnforcementObserved,
			Action:        resourcepolicy.ActionNotify,
			Durability:    resourcepolicy.DurabilityNone,
			LimitValue:    1,
			ModelSelector: "gpt-4o",
			Window:        resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowLifetime},
		},
		resourcepolicy.QuotaRule{
			ID:            obs2ID,
			Metric:        resourcepolicy.MetricToken,
			Enforcement:   resourcepolicy.EnforcementObserved,
			Action:        resourcepolicy.ActionNotify,
			Durability:    resourcepolicy.DurabilityNone,
			LimitValue:    100,
			ModelSelector: "gpt-4o",
			Window:        resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowLifetime},
		},
	)

	if err := policies.CreatePolicy(ctx, resourcepolicy.QuotaPolicy{
		ID:       polID,
		Name:     "matrix-snap-policy",
		Revision: 1,
		State:    resourcepolicy.StateActive,
		PolicySpec: resourcepolicy.PolicySpec{
			Enforcement: resourcepolicy.EnforcementObserved,
			Action:      resourcepolicy.ActionNotify,
			ModelAccess: &resourcepolicy.ModelAccessSpec{
				RuleID:               resourcepolicy.RuleID("cc030000000000000000000000000001"),
				Mode:                 resourcepolicy.ModelAccessAllowlist,
				Models:               []string{"gpt-4o"},
				DenyReservedPrefixes: true,
			},
			IPAccess: &resourcepolicy.IPAccessSpec{
				RuleID: resourcepolicy.RuleID("cc030000000000000000000000000002"),
				Mode:   resourcepolicy.IPAccessAllowlist,
				CIDRs:  []string{"10.1.0.0/16"},
			},
			EndpointAccess: &resourcepolicy.EndpointAccessSpec{
				RuleID:    resourcepolicy.RuleID("cc030000000000000000000000000003"),
				Mode:      resourcepolicy.EndpointAccessAllowlist,
				Protocols: []string{"openai_chat"},
			},
			ScheduleAccess: &resourcepolicy.ScheduleAccessSpec{
				RuleID:   resourcepolicy.RuleID("cc030000000000000000000000000004"),
				Mode:     resourcepolicy.ScheduleAccessModeAllowlist,
				Timezone: "UTC",
				Windows:  []resourcepolicy.ScheduleWindowSpec{{Days: []int{int(time.Monday)}, StartMinute: 9 * 60, EndMinute: 17 * 60}},
			},
			Traffic: &resourcepolicy.TrafficSpec{
				RPM:                 100,
				Burst:               100,
				MaxConcurrent:       5,
				MaxRequestBodyBytes: 1_048_576,
				ModelLimits: []resourcepolicy.ModelTrafficSpec{{
					RuleID:        resourcepolicy.RuleID("cc030000000000000000000000000005"),
					Model:         "gpt-4o",
					RPM:           50,
					Burst:         50,
					MaxConcurrent: 3,
				}},
			},
			Rules: rules,
		},
		CreatedAtMS: nowMS,
		UpdatedAtMS: nowMS,
	}); err != nil {
		t.Fatalf("CreatePolicy: %v", err)
	}
	if _, err := policies.UpsertBinding(ctx, createdKey.Key.ID, polID, true, nowMS); err != nil {
		t.Fatalf("UpsertBinding: %v", err)
	}

	// Create 7 active pools x 16 rules + 1 disabled pool x 16 rules (disabled pool MUST be omitted from snapshot!).
	activePoolCount := 7
	for p := range resourcepolicy.MaxPoolsPerKey {
		poolID, err := resourcepolicy.ParsePoolID(fmt.Sprintf("dd%02x%028x", p+1, p+1))
		if err != nil {
			t.Fatalf("ParsePoolID: %v", err)
		}
		state := resourcepolicy.StateActive
		if p == activePoolCount {
			state = resourcepolicy.StateDisabled
		}
		pRules := make([]resourcepolicy.QuotaRule, 0, resourcepolicy.MaxPoolRules)
		if p == 0 {
			// Pool 0 carries two overlapping Soft token rules on gpt-4o (600 tight -> blocked, 1500 loose -> within limit)
			// plus 14 Hard rules = 16 rules total.
			pRules = append(pRules,
				resourcepolicy.QuotaRule{
					ID:            resourcepolicy.RuleID(fmt.Sprintf("ee%02x%028x", p+1, 1)),
					Metric:        resourcepolicy.MetricToken,
					Enforcement:   resourcepolicy.EnforcementSoft,
					Action:        resourcepolicy.ActionReject,
					Durability:    resourcepolicy.DurabilityNone,
					LimitValue:    600,
					ModelSelector: "gpt-4o",
					Window:        resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: &dur60s},
				},
				resourcepolicy.QuotaRule{
					ID:            resourcepolicy.RuleID(fmt.Sprintf("ee%02x%028x", p+1, 2)),
					Metric:        resourcepolicy.MetricToken,
					Enforcement:   resourcepolicy.EnforcementSoft,
					Action:        resourcepolicy.ActionReject,
					Durability:    resourcepolicy.DurabilityNone,
					LimitValue:    1500,
					ModelSelector: "gpt-4o",
					Window:        resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: &dur60s},
				},
			)
		}
		for len(pRules) < resourcepolicy.MaxPoolRules {
			idx := len(pRules) + 1
			pRules = append(pRules, resourcepolicy.QuotaRule{
				ID:          resourcepolicy.RuleID(fmt.Sprintf("ee%02x%028x", p+1, idx)),
				Metric:      resourcepolicy.MetricRequest,
				Enforcement: resourcepolicy.EnforcementHard,
				Action:      resourcepolicy.ActionReject,
				Durability:  resourcepolicy.DurabilityCrashDurable,
				LimitValue:  int64(200 + p*20 + idx),
				Window:      resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowLifetime},
			})
		}
		if err := policies.CreatePool(ctx, resourcepolicy.SharedQuotaPool{
			ID:          poolID,
			Name:        fmt.Sprintf("snap-pool-%d", p+1),
			Revision:    1,
			State:       state,
			Rules:       pRules,
			CreatedAtMS: nowMS,
			UpdatedAtMS: nowMS,
		}); err != nil {
			t.Fatalf("CreatePool #%d: %v", p+1, err)
		}
		if _, _, err := policies.AddPoolMember(ctx, poolID, createdKey.Key.ID, nowMS); err != nil {
			t.Fatalf("AddPoolMember #%d: %v", p+1, err)
		}
	}

	// Seed 800 tokens on gpt-4o -> triggers personal softTightID (500) and pool 0 soft rule (600),
	// while personal softLooseID (1200) stays within limit and Observed rules are excluded!
	insertUsageEvent(t, db, 1, createdKey.Key.ID, nowMS-5_000, "gpt-4o", 800)
	setProjectionReady(t, db, 1)

	snap, err := keySvc.BuildPolicySnapshot(ctx, "inst-matrix", "gen-matrix")
	if err != nil {
		t.Fatalf("BuildPolicySnapshot: %v", err)
	}
	assertStrictSnapshotJSON(t, snap)

	// 1. Global config preserved across all 4 sections.
	if snap.GlobalAccess == nil || snap.GlobalAccess.IPAccess == nil || snap.GlobalAccess.EndpointAccess == nil || snap.GlobalAccess.ScheduleAccess == nil || snap.GlobalTraffic == nil {
		t.Fatalf("GlobalAccess/GlobalTraffic incomplete: access=%+v traffic=%+v", snap.GlobalAccess, snap.GlobalTraffic)
	}
	// 2. Disabled 8th pool omitted; 7 active pools published!
	if len(snap.Pools) != activePoolCount {
		t.Fatalf("snap.Pools = %d, want %d active pools (disabled pool excluded)", len(snap.Pools), activePoolCount)
	}
	// Verify pool 0 has 14 Hard rules (Observed + Soft excluded from RequestQuota) + 1 SoftQuota hold,
	// and pools 1..6 each have 16 Hard rules, with globally unique RuleIDs across all published rules!
	seenRuleIDs := make(map[string]struct{})
	for i, p := range snap.Pools {
		if i == 0 {
			if len(p.RequestQuota) != 14 {
				t.Fatalf("pool 0 RequestQuota = %d, want 14 (Observed & Soft excluded)", len(p.RequestQuota))
			}
			if len(p.SoftQuota) != 1 || p.SoftQuota[0].Limit != 600 || p.SoftQuota[0].Used != 800 {
				t.Fatalf("pool 0 SoftQuota = %+v, want 1 hold (limit=600, used=800)", p.SoftQuota)
			}
		} else if len(p.RequestQuota) != resourcepolicy.MaxPoolRules {
			t.Fatalf("pool %d RequestQuota = %d, want %d", i, len(p.RequestQuota), resourcepolicy.MaxPoolRules)
		}
		for _, r := range p.RequestQuota {
			if _, dup := seenRuleIDs[r.RuleID]; dup {
				t.Fatalf("duplicate published pool ruleId %s", r.RuleID)
			}
			seenRuleIDs[r.RuleID] = struct{}{}
		}
	}

	// 3. Key entry: 12 Hard rules (Observed & Soft excluded), 1 Soft hold (softTightID only), 7 active PoolIDs, all 4 ACLs + Traffic.
	kEntry := findSnapshotKey(t, snap, string(createdKey.Key.ID))
	if len(kEntry.PoolIDs) != activePoolCount {
		t.Fatalf("kEntry.PoolIDs = %d, want %d active pools", len(kEntry.PoolIDs), activePoolCount)
	}
	if kEntry.RequestQuota == nil || len(kEntry.RequestQuota.Rules) != 12 {
		t.Fatalf("kEntry.RequestQuota = %+v, want 12 Hard rules (Observed & Soft excluded)", kEntry.RequestQuota)
	}
	for _, r := range kEntry.RequestQuota.Rules {
		if r.RuleID == string(obs1ID) || r.RuleID == string(obs2ID) || r.RuleID == string(softTightID) || r.RuleID == string(softLooseID) {
			t.Fatalf("non-Hard rule %s leaked into RequestQuota!", r.RuleID)
		}
		if _, dup := seenRuleIDs[r.RuleID]; dup {
			t.Fatalf("duplicate published ruleId %s", r.RuleID)
		}
		seenRuleIDs[r.RuleID] = struct{}{}
	}
	if kEntry.SoftQuota == nil || len(kEntry.SoftQuota.Holds) != 1 || kEntry.SoftQuota.Holds[0].RuleID != string(softTightID) {
		t.Fatalf("kEntry.SoftQuota = %+v, want only softTightID %s", kEntry.SoftQuota, softTightID)
	}
	if kEntry.ModelAccess == nil || kEntry.IPAccess == nil || kEntry.EndpointAccess == nil || kEntry.ScheduleAccess == nil || kEntry.Traffic == nil || len(kEntry.Traffic.ModelLimits) != 1 {
		t.Fatalf("kEntry ACLs/Traffic incomplete: %+v", kEntry)
	}
}
