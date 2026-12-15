package policystore_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/adapters/sqlite/policystore"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	ports "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/ports/policystore"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
)

func openStage4PolicyTestDB(t *testing.T) (ports.Repository, func(int) identity.APIKeyID) {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "policystore_stage4.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := sqlite.Migrate(db); err != nil {
		t.Fatalf("sqlite.Migrate: %v", err)
	}
	makeKey := func(i int) identity.APIKeyID {
		kID, err := identity.NewAPIKeyID()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`insert into gateway_api_key_identities (id, revision, lifecycle, created_at_ms, updated_at_ms)
			values (?, 1, 'active', ?, ?)`, string(kID), int64(1000+i), int64(1000+i)); err != nil {
			t.Fatalf("insert identity: %v", err)
		}
		return kID
	}
	return policystore.New(db), makeKey
}

func TestStage4PolicyPersistenceAndRetiredRuleIDAntiReuse(t *testing.T) {
	repo, _ := openStage4PolicyTestDB(t)
	ctx := context.Background()

	pid, _ := resourcepolicy.NewPolicyID()
	rSoft, _ := resourcepolicy.NewRuleID()
	rRPS, _ := resourcepolicy.NewRuleID()
	rWS, _ := resourcepolicy.NewRuleID()
	rMod, _ := resourcepolicy.NewRuleID()
	rIP, _ := resourcepolicy.NewRuleID()
	rEP, _ := resourcepolicy.NewRuleID()
	rNewIP, _ := resourcepolicy.NewRuleID()

	dur := int64(60_000)
	policy := resourcepolicy.QuotaPolicy{
		ID:       pid,
		Name:     "Stage 4 Full Policy",
		Revision: resourcepolicy.InitialRevision,
		State:    resourcepolicy.StateActive,
		PolicySpec: resourcepolicy.PolicySpec{
			Enforcement: resourcepolicy.EnforcementObserved,
			Action:      resourcepolicy.ActionNotify,
			Rules: []resourcepolicy.QuotaRule{
				{
					ID:            rSoft,
					Metric:        resourcepolicy.MetricToken,
					LimitValue:    50_000,
					Window:        resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowFirstUse, DurationMS: &dur},
					ModelSelector: "gpt-4o",
					Enforcement:   resourcepolicy.EnforcementSoft,
					Action:        resourcepolicy.ActionReject,
					Durability:    resourcepolicy.DurabilityNone,
				},
			},
			Traffic: &resourcepolicy.TrafficSpec{
				RPS:                 5,
				RPSBurst:            10,
				RPSRuleID:           rRPS,
				MaxWSConnections:    2,
				WSConnectionsRuleID: rWS,
				ModelLimits: []resourcepolicy.ModelTrafficSpec{
					{RuleID: rMod, Model: "gpt-4o", RPM: 30, Burst: 5},
				},
			},
			IPAccess: &resourcepolicy.IPAccessSpec{
				RuleID: rIP,
				Mode:   resourcepolicy.IPAccessAllowlist,
				CIDRs:  []string{"10.0.0.0/8", "192.168.1.5"},
			},
			EndpointAccess: &resourcepolicy.EndpointAccessSpec{
				RuleID:                     rEP,
				Mode:                       resourcepolicy.EndpointAccessAllowlist,
				Protocols:                  []string{"openai_chat"},
				Endpoints:                  []string{"/v1/chat/completions"},
				DenyUngovernedSpecialPaths: true,
			},
		},
		CreatedAtMS: 1000,
		UpdatedAtMS: 1000,
	}

	if err := repo.CreatePolicy(ctx, policy); err != nil {
		t.Fatalf("CreatePolicy: %v", err)
	}
	loaded, err := repo.LoadPolicy(ctx, pid)
	if err != nil {
		t.Fatalf("LoadPolicy: %v", err)
	}
	if loaded.Rules[0].ModelSelector != "gpt-4o" || loaded.Rules[0].Window.Kind != resourcepolicy.WindowFirstUse {
		t.Fatalf("loaded rule = %+v", loaded.Rules[0])
	}
	if loaded.Traffic == nil || loaded.Traffic.RPS != 5 || loaded.Traffic.MaxWSConnections != 2 || len(loaded.Traffic.ModelLimits) != 1 || loaded.Traffic.ModelLimits[0].RuleID != rMod {
		t.Fatalf("loaded traffic = %+v", loaded.Traffic)
	}
	if loaded.IPAccess == nil || loaded.IPAccess.RuleID != rIP || !slices.Equal(loaded.IPAccess.CIDRs, []string{"10.0.0.0/8", "192.168.1.5"}) {
		t.Fatalf("loaded ipAccess = %+v", loaded.IPAccess)
	}
	if loaded.EndpointAccess == nil || loaded.EndpointAccess.RuleID != rEP || !loaded.EndpointAccess.DenyUngovernedSpecialPaths {
		t.Fatalf("loaded endpointAccess = %+v", loaded.EndpointAccess)
	}

	// Update policy removing IPAccess (retires rIP) and changing ModelLimits.
	updatedSpec := loaded.PolicySpec
	updatedSpec.IPAccess = &resourcepolicy.IPAccessSpec{
		RuleID: rNewIP,
		Mode:   resourcepolicy.IPAccessDenylist,
		CIDRs:  []string{"203.0.113.0/24"},
	}
	updated, err := repo.UpdatePolicy(ctx, pid, loaded.Revision, "Stage 4 Updated", updatedSpec, 2000)
	if err != nil {
		t.Fatalf("UpdatePolicy: %v", err)
	}
	if updated.Revision != 2 {
		t.Fatalf("revision = %d, want 2", updated.Revision)
	}

	// Attempting to reuse retired rIP as RPSRuleID MUST fail with ErrRuleIDRetired.
	reuseSpec := updated.PolicySpec
	reuseSpec.Traffic.RPSRuleID = rIP
	if _, err := repo.UpdatePolicy(ctx, pid, updated.Revision, "Reuse Retired", reuseSpec, 3000); !errors.Is(err, ports.ErrRuleIDRetired) {
		t.Fatalf("reusing retired rIP: err = %v, want ErrRuleIDRetired", err)
	}
}

func TestStage4GlobalConfigPoolsMembershipsAndFirstUseAnchors(t *testing.T) {
	repo, makeKey := openStage4PolicyTestDB(t)
	ctx := context.Background()

	// Default GlobalConfig starts at revision 1 with empty specs.
	cfg0, err := repo.LoadGlobalConfig(ctx)
	if err != nil {
		t.Fatalf("LoadGlobalConfig default: %v", err)
	}
	if cfg0.Revision != resourcepolicy.InitialRevision || cfg0.GlobalAccess != nil || cfg0.GlobalTraffic != nil {
		t.Fatalf("default global config = %+v", cfg0)
	}

	rGIP, _ := resourcepolicy.NewRuleID()
	rGEP, _ := resourcepolicy.NewRuleID()
	rev1 := resourcepolicy.Revision(1)
	cfg1, err := repo.UpdateGlobalConfig(ctx, resourcepolicy.GlobalGovernanceConfig{
		GlobalAccess: &resourcepolicy.GlobalAccessSpec{
			IPAccess:       &resourcepolicy.IPAccessSpec{RuleID: rGIP, Mode: resourcepolicy.IPAccessAllowlist, CIDRs: []string{"10.0.0.0/8"}},
			EndpointAccess: &resourcepolicy.EndpointAccessSpec{RuleID: rGEP, Mode: resourcepolicy.EndpointAccessAllowlist, Protocols: []string{"openai_chat"}},
		},
		GlobalTraffic: &resourcepolicy.GlobalTrafficSpec{
			GlobalRPM:        1000,
			GlobalBurst:      200,
			GlobalRPS:        50,
			GlobalRPSBurst:   100,
			MaxWSConnections: 64,
			IPRPM:            120,
			IPMaxConcurrent:  8,
		},
	}, &rev1, 5000)
	if err != nil {
		t.Fatalf("UpdateGlobalConfig: %v", err)
	}
	if cfg1.Revision != 2 || cfg1.GlobalTraffic == nil || cfg1.GlobalTraffic.GlobalRPS != 50 {
		t.Fatalf("cfg1 = %+v", cfg1)
	}

	// Stale expectedRevision rejected with ErrRevisionConflict.
	if _, err := repo.UpdateGlobalConfig(ctx, cfg1, &rev1, 6000); !errors.Is(err, ports.ErrRevisionConflict) {
		t.Fatalf("stale UpdateGlobalConfig err = %v, want ErrRevisionConflict", err)
	}

	// Shared pool CRUD + retired RuleIDs + membership bounds + DeletePool with members 409.
	poolID, _ := resourcepolicy.NewPoolID()
	r1, _ := resourcepolicy.NewRuleID()
	r2, _ := resourcepolicy.NewRuleID()
	r3, _ := resourcepolicy.NewRuleID()
	pool := resourcepolicy.SharedQuotaPool{
		ID:       poolID,
		Name:     "Org Shared Pool",
		Revision: resourcepolicy.InitialRevision,
		State:    resourcepolicy.StateActive,
		Rules: []resourcepolicy.QuotaRule{
			{ID: r1, Metric: resourcepolicy.MetricToken, LimitValue: 100_000, Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowLifetime}, Enforcement: resourcepolicy.EnforcementSoft, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone},
		},
		CreatedAtMS: 1000,
		UpdatedAtMS: 1000,
	}
	if err := repo.CreatePool(ctx, pool); err != nil {
		t.Fatalf("CreatePool: %v", err)
	}
	updatedPool, err := repo.UpdatePool(ctx, poolID, 1, "Org Pool v2", []resourcepolicy.QuotaRule{
		{ID: r2, Metric: resourcepolicy.MetricRequest, LimitValue: 500, Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowLifetime}, Enforcement: resourcepolicy.EnforcementHard, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityCrashDurable},
	}, 2000)
	if err != nil {
		t.Fatalf("UpdatePool: %v", err)
	}
	if updatedPool.Revision != 2 {
		t.Fatalf("pool rev = %d, want 2", updatedPool.Revision)
	}
	// Retired r1 cannot be reused on pool.
	if _, err := repo.UpdatePool(ctx, poolID, 2, "Reuse r1", []resourcepolicy.QuotaRule{
		{ID: r1, Metric: resourcepolicy.MetricToken, LimitValue: 100, Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowLifetime}, Enforcement: resourcepolicy.EnforcementSoft, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone},
	}, 3000); !errors.Is(err, ports.ErrRuleIDRetired) {
		t.Fatalf("pool retired rule reuse err = %v, want ErrRuleIDRetired", err)
	}
	if updatedPool, err = repo.SetPoolState(ctx, poolID, 2, resourcepolicy.StateDisabled, 3000); err != nil || updatedPool.State != resourcepolicy.StateDisabled {
		t.Fatalf("SetPoolState: %+v err=%v", updatedPool, err)
	}

	k1 := makeKey(1)
	if _, added, err := repo.AddPoolMember(ctx, poolID, k1, 4000); err != nil || !added {
		t.Fatalf("AddPoolMember k1: added=%v err=%v", added, err)
	}
	// Idempotent repeat add returns added=false.
	if _, added, err := repo.AddPoolMember(ctx, poolID, k1, 4001); err != nil || added {
		t.Fatalf("repeat AddPoolMember k1: added=%v err=%v", added, err)
	}
	// DeletePool with active member MUST fail with ErrPoolInUse.
	if err := repo.DeletePool(ctx, poolID, 5000); !errors.Is(err, ports.ErrPoolInUse) {
		t.Fatalf("DeletePool with member err = %v, want ErrPoolInUse", err)
	}

	// Enforce MaxPoolsPerKey = 8.
	for i := range resourcepolicy.MaxPoolsPerKey - 1 {
		pExtra, _ := resourcepolicy.NewPoolID()
		rExtra, _ := resourcepolicy.NewRuleID()
		if err := repo.CreatePool(ctx, resourcepolicy.SharedQuotaPool{
			ID: pExtra, Name: fmt.Sprintf("Extra %d", i), Revision: 1, State: resourcepolicy.StateActive,
			Rules:       []resourcepolicy.QuotaRule{{ID: rExtra, Metric: resourcepolicy.MetricToken, LimitValue: 10, Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowLifetime}, Enforcement: resourcepolicy.EnforcementSoft, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone}},
			CreatedAtMS: int64(5100 + i), UpdatedAtMS: int64(5100 + i),
		}); err != nil {
			t.Fatalf("CreatePool extra %d: %v", i, err)
		}
		if _, _, err := repo.AddPoolMember(ctx, pExtra, k1, int64(5200+i)); err != nil {
			t.Fatalf("AddPoolMember extra %d: %v", i, err)
		}
	}
	pNinth, _ := resourcepolicy.NewPoolID()
	if err := repo.CreatePool(ctx, resourcepolicy.SharedQuotaPool{
		ID: pNinth, Name: "Ninth Pool", Revision: 1, State: resourcepolicy.StateActive,
		Rules:       []resourcepolicy.QuotaRule{{ID: r3, Metric: resourcepolicy.MetricToken, LimitValue: 10, Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowLifetime}, Enforcement: resourcepolicy.EnforcementSoft, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone}},
		CreatedAtMS: 6000, UpdatedAtMS: 6000,
	}); err != nil {
		t.Fatalf("CreatePool ninth: %v", err)
	}
	if _, _, err := repo.AddPoolMember(ctx, pNinth, k1, 6001); !errors.Is(err, ports.ErrPoolLimitExceeded) {
		t.Fatalf("9th pool member err = %v, want ErrPoolLimitExceeded", err)
	}

	// Remove k1 from poolID then DeletePool succeeds.
	if err := repo.RemovePoolMember(ctx, poolID, k1, 7000); err != nil {
		t.Fatalf("RemovePoolMember: %v", err)
	}
	if err := repo.DeletePool(ctx, poolID, 7001); err != nil {
		t.Fatalf("DeletePool after removing member: %v", err)
	}

	// FirstUseAnchor immutability: once seeded, earlier/later values do not overwrite.
	anchor1, err := repo.EnsureFirstUseAnchor(ctx, "key", string(k1), policystore.FirstUseBasis("gpt-4o"), 1_700_000_000_000, 1_700_000_000_500)
	if err != nil || anchor1 != 1_700_000_000_000 {
		t.Fatalf("EnsureFirstUseAnchor 1 = (%d, %v)", anchor1, err)
	}
	anchor2, err := repo.EnsureFirstUseAnchor(ctx, "key", string(k1), policystore.FirstUseBasis("gpt-4o"), 1_700_000_999_000, 1_700_000_999_500)
	if err != nil || anchor2 != 1_700_000_000_000 {
		t.Fatalf("EnsureFirstUseAnchor 2 = (%d, %v), want immutable %d", anchor2, err, anchor1)
	}
}
