package policystore_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/adapters/sqlite/policystore"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	ports "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/ports/policystore"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
)

func TestStage5BPolicyAndGlobalPersistenceRoundTripAndRetiredScheduleRuleID(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "policystore_stage5b.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer db.Close()
	if err := sqlite.Migrate(db); err != nil {
		t.Fatalf("sqlite.Migrate: %v", err)
	}
	repo := policystore.New(db)

	pid, _ := resourcepolicy.NewPolicyID()
	rConc, _ := resourcepolicy.NewRuleID()
	rSched, _ := resourcepolicy.NewRuleID()
	rSched2, _ := resourcepolicy.NewRuleID()

	policy := resourcepolicy.QuotaPolicy{
		ID:       pid,
		Name:     "Stage 5B Policy",
		Revision: resourcepolicy.InitialRevision,
		State:    resourcepolicy.StateActive,
		PolicySpec: resourcepolicy.PolicySpec{
			Enforcement: resourcepolicy.EnforcementObserved,
			Action:      resourcepolicy.ActionNotify,
			Traffic: &resourcepolicy.TrafficSpec{
				MaxConcurrent:     8,
				ConcurrencyRuleID: rConc,
				QueueMaxDepth:     64,
				QueueTimeoutMs:    15_000,
			},
			ScheduleAccess: &resourcepolicy.ScheduleAccessSpec{
				RuleID:   rSched,
				Mode:     resourcepolicy.ScheduleAccessModeAllowlist,
				Timezone: "Asia/Shanghai",
				Windows: []resourcepolicy.ScheduleWindowSpec{
					{Days: []int{1, 2, 3, 4, 5}, StartMinute: 540, EndMinute: 1080},
					{Days: []int{5}, StartMinute: 1320, EndMinute: 120},
				},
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
	if loaded.Traffic == nil || loaded.Traffic.QueueMaxDepth != 64 || loaded.Traffic.QueueTimeoutMs != 15_000 {
		t.Fatalf("loaded traffic = %+v", loaded.Traffic)
	}
	if loaded.ScheduleAccess == nil || loaded.ScheduleAccess.RuleID != rSched || loaded.ScheduleAccess.Timezone != "Asia/Shanghai" || len(loaded.ScheduleAccess.Windows) != 2 {
		t.Fatalf("loaded scheduleAccess = %+v", loaded.ScheduleAccess)
	}
	if !slices.Equal(loaded.ScheduleAccess.Windows[1].Days, []int{5}) || loaded.ScheduleAccess.Windows[1].StartMinute != 1320 || loaded.ScheduleAccess.Windows[1].EndMinute != 120 {
		t.Fatalf("loaded cross-midnight window = %+v", loaded.ScheduleAccess.Windows[1])
	}

	// No-op update with identical Stage 5B fields must not bump revision.
	noop, err := repo.UpdatePolicy(ctx, pid, loaded.Revision, loaded.Name, loaded.PolicySpec, 2000)
	if err != nil {
		t.Fatalf("noop UpdatePolicy: %v", err)
	}
	if noop.Revision != loaded.Revision {
		t.Fatalf("noop revision bumped: %d -> %d", loaded.Revision, noop.Revision)
	}

	// Updating queue depth bumps revision; removing scheduleAccess retires rSched.
	spec2 := loaded.PolicySpec
	spec2.Traffic = &resourcepolicy.TrafficSpec{
		MaxConcurrent:     8,
		ConcurrencyRuleID: rConc,
		QueueMaxDepth:     128,
		QueueTimeoutMs:    20_000,
	}
	spec2.ScheduleAccess = nil
	updated, err := repo.UpdatePolicy(ctx, pid, loaded.Revision, loaded.Name, spec2, 3000)
	if err != nil {
		t.Fatalf("UpdatePolicy remove schedule: %v", err)
	}
	if updated.Revision != 2 || updated.ScheduleAccess != nil || updated.Traffic.QueueMaxDepth != 128 {
		t.Fatalf("unexpected updated policy: %+v", updated)
	}

	// Reusing retired schedule RuleID must fail with ErrRuleIDRetired.
	specReuse := updated.PolicySpec
	specReuse.ScheduleAccess = &resourcepolicy.ScheduleAccessSpec{
		RuleID:   rSched,
		Mode:     resourcepolicy.ScheduleAccessModeDenylist,
		Timezone: "UTC",
		Windows:  []resourcepolicy.ScheduleWindowSpec{{Days: []int{0}, StartMinute: 0, EndMinute: 1440}},
	}
	if _, err := repo.UpdatePolicy(ctx, pid, updated.Revision, updated.Name, specReuse, 4000); !errors.Is(err, ports.ErrRuleIDRetired) {
		t.Fatalf("reusing retired schedule RuleID err = %v, want ErrRuleIDRetired", err)
	}

	// Using a fresh RuleID succeeds.
	specReuse.ScheduleAccess.RuleID = rSched2
	updated2, err := repo.UpdatePolicy(ctx, pid, updated.Revision, updated.Name, specReuse, 4000)
	if err != nil || updated2.Revision != 3 || updated2.ScheduleAccess == nil || updated2.ScheduleAccess.RuleID != rSched2 {
		t.Fatalf("UpdatePolicy fresh schedule RuleID: %+v (%v)", updated2, err)
	}

	// Corrupt schedule_access_json with unknown field must fail closed on load.
	if _, err := db.Exec(`update gateway_quota_policies set schedule_access_json = '{"ruleId":"`+string(rSched2)+`","mode":"denylist","timezone":"UTC","windows":[{"days":[0],"startMinute":0,"endMinute":60}],"extra":1}' where id = ?`, string(pid)); err != nil {
		t.Fatalf("corrupt schedule_access_json: %v", err)
	}
	if _, err := repo.LoadPolicy(ctx, pid); err == nil {
		t.Fatal("expected strict DisallowUnknownFields failure for corrupt schedule_access_json")
	}

	// Global config with ScheduleAccess, AnomalyIPBan, and global queue settings.
	rGSched, _ := resourcepolicy.NewRuleID()
	rGBan, _ := resourcepolicy.NewRuleID()
	g1, err := repo.UpdateGlobalConfig(ctx, resourcepolicy.GlobalGovernanceConfig{
		GlobalAccess: &resourcepolicy.GlobalAccessSpec{
			ScheduleAccess: &resourcepolicy.ScheduleAccessSpec{
				RuleID:   rGSched,
				Mode:     resourcepolicy.ScheduleAccessModeAllowlist,
				Timezone: "UTC",
				Windows:  []resourcepolicy.ScheduleWindowSpec{{Days: []int{1, 2, 3, 4, 5}, StartMinute: 480, EndMinute: 1200}},
			},
			AnomalyIPBan: &resourcepolicy.AnomalyIPBanSpec{
				RuleID:             rGBan,
				Enabled:            true,
				FailureThreshold:   10,
				WindowSeconds:      120,
				BanDurationSeconds: 600,
				MaxTrackedIPs:      1024,
				ExemptCIDRs:        []string{"10.0.0.0/8"},
			},
		},
		GlobalTraffic: &resourcepolicy.GlobalTrafficSpec{
			MaxConcurrentRequests: 256,
			QueueMaxDepth:         512,
			QueueTimeoutMs:        10_000,
		},
	}, nil, 5000)
	if err != nil {
		t.Fatalf("UpdateGlobalConfig: %v", err)
	}
	gLoaded, err := repo.LoadGlobalConfig(ctx)
	if err != nil {
		t.Fatalf("LoadGlobalConfig: %v", err)
	}
	if gLoaded.Revision != g1.Revision || gLoaded.GlobalTraffic == nil || gLoaded.GlobalTraffic.QueueMaxDepth != 512 || gLoaded.GlobalTraffic.QueueTimeoutMs != 10_000 {
		t.Fatalf("loaded global traffic = %+v", gLoaded.GlobalTraffic)
	}
	if gLoaded.GlobalAccess == nil || gLoaded.GlobalAccess.ScheduleAccess == nil || gLoaded.GlobalAccess.AnomalyIPBan == nil {
		t.Fatalf("loaded global access = %+v", gLoaded.GlobalAccess)
	}
	if !gLoaded.GlobalAccess.AnomalyIPBan.Enabled || gLoaded.GlobalAccess.AnomalyIPBan.FailureThreshold != 10 || !slices.Equal(gLoaded.GlobalAccess.AnomalyIPBan.ExemptCIDRs, []string{"10.0.0.0/8"}) {
		t.Fatalf("loaded anomalyIpBan = %+v", gLoaded.GlobalAccess.AnomalyIPBan)
	}
	// Removing global ScheduleAccess / AnomalyIPBan retires their RuleIDs and rejects explicit reuse.
	g2, err := repo.UpdateGlobalConfig(ctx, resourcepolicy.GlobalGovernanceConfig{}, &g1.Revision, 6000)
	if err != nil {
		t.Fatalf("clear global config: %v", err)
	}
	if _, err := repo.UpdateGlobalConfig(ctx, resourcepolicy.GlobalGovernanceConfig{
		GlobalAccess: &resourcepolicy.GlobalAccessSpec{
			ScheduleAccess: &resourcepolicy.ScheduleAccessSpec{
				RuleID:   rGSched,
				Mode:     resourcepolicy.ScheduleAccessModeAllowlist,
				Timezone: "Asia/Shanghai",
				Windows:  []resourcepolicy.ScheduleWindowSpec{{Days: []int{1}, StartMinute: 0, EndMinute: 1440}},
			},
		},
	}, &g2.Revision, 7000); !errors.Is(err, ports.ErrRuleIDRetired) {
		t.Fatalf("reusing retired global schedule ruleId = %v, want ErrRuleIDRetired", err)
	}
	if _, err := repo.UpdateGlobalConfig(ctx, resourcepolicy.GlobalGovernanceConfig{
		GlobalAccess: &resourcepolicy.GlobalAccessSpec{
			AnomalyIPBan: &resourcepolicy.AnomalyIPBanSpec{
				RuleID:             rGBan,
				Enabled:            true,
				FailureThreshold:   5,
				WindowSeconds:      60,
				BanDurationSeconds: 120,
			},
		},
	}, &g2.Revision, 7000); !errors.Is(err, ports.ErrRuleIDRetired) {
		t.Fatalf("reusing retired global anomalyIpBan ruleId = %v, want ErrRuleIDRetired", err)
	}
}
