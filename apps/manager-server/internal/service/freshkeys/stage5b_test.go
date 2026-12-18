package freshkeys_test

import (
	"context"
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
)

func TestStage5BPolicySnapshotV4RoundTrip(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "stage5b_snap.sqlite"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer db.Close()
	if err := sqlite.Migrate(db); err != nil {
		t.Fatalf("sqlite.Migrate: %v", err)
	}

	nowMS := int64(1_760_000_000_000)
	protector, err := security.NewProtector([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("NewProtector: %v", err)
	}
	keySvc := freshkeys.New(
		repo.New(db),
		protector,
		freshkeys.WithClock(func() int64 { return nowMS }),
	)
	policies := policystore.New(db)

	reqID, _ := identity.NewAPIKeyID()
	createdKey, _, err := keySvc.CreateNamed(ctx, string(reqID), "Stage5B Snap Key")
	if err != nil {
		t.Fatalf("CreateNamed: %v", err)
	}

	rGSched, _ := resourcepolicy.NewRuleID()
	rGBan, _ := resourcepolicy.NewRuleID()
	if _, err := policies.UpdateGlobalConfig(ctx, resourcepolicy.GlobalGovernanceConfig{
		GlobalAccess: &resourcepolicy.GlobalAccessSpec{
			ScheduleAccess: &resourcepolicy.ScheduleAccessSpec{
				RuleID:   rGSched,
				Mode:     resourcepolicy.ScheduleAccessModeAllowlist,
				Timezone: "Asia/Tokyo",
				Windows:  []resourcepolicy.ScheduleWindowSpec{{Days: []int{1, 2, 3, 4, 5}, StartMinute: 540, EndMinute: 1080}},
			},
			AnomalyIPBan: &resourcepolicy.AnomalyIPBanSpec{
				RuleID:             rGBan,
				Enabled:            true,
				FailureThreshold:   25,
				WindowSeconds:      60,
				BanDurationSeconds: 900,
				MaxTrackedIPs:      512,
				ExemptCIDRs:        []string{"10.0.0.0/8"},
			},
		},
		GlobalTraffic: &resourcepolicy.GlobalTrafficSpec{
			MaxConcurrentRequests: 128,
			QueueMaxDepth:         256,
			QueueTimeoutMs:        10_000,
		},
		UpdatedAtMS: nowMS,
	}, nil, nowMS); err != nil {
		t.Fatalf("UpdateGlobalConfig: %v", err)
	}

	polID, _ := resourcepolicy.NewPolicyID()
	rConc, _ := resourcepolicy.NewRuleID()
	rKeySched, _ := resourcepolicy.NewRuleID()
	if err := policies.CreatePolicy(ctx, resourcepolicy.QuotaPolicy{
		ID:       polID,
		Name:     "Stage5B Snap Policy",
		Revision: resourcepolicy.InitialRevision,
		State:    resourcepolicy.StateActive,
		PolicySpec: resourcepolicy.PolicySpec{
			Enforcement: resourcepolicy.EnforcementObserved,
			Action:      resourcepolicy.ActionNotify,
			Traffic: &resourcepolicy.TrafficSpec{
				MaxConcurrent:     4,
				ConcurrencyRuleID: rConc,
				QueueMaxDepth:     16,
				QueueTimeoutMs:    3_500,
			},
			ScheduleAccess: &resourcepolicy.ScheduleAccessSpec{
				RuleID:   rKeySched,
				Mode:     resourcepolicy.ScheduleAccessModeDenylist,
				Timezone: "UTC",
				Windows:  []resourcepolicy.ScheduleWindowSpec{{Days: []int{0, 6}, StartMinute: 1320, EndMinute: 360}},
			},
		},
		CreatedAtMS: nowMS,
		UpdatedAtMS: nowMS,
	}); err != nil {
		t.Fatalf("CreatePolicy: %v", err)
	}
	if _, err := policies.UpsertBinding(ctx, createdKey.Key.ID, polID, true, nowMS); err != nil {
		t.Fatalf("UpsertBinding: %v", err)
	}

	snap, err := keySvc.BuildPolicySnapshot(ctx, "inst-5b", "gen-5b")
	if err != nil {
		t.Fatalf("BuildPolicySnapshot: %v", err)
	}
	assertStrictSnapshotJSON(t, snap)
	if snap.SchemaVersion != 4 || freshkeys.PolicySnapshotSchemaVersion != 4 {
		t.Fatalf("SchemaVersion = %d (const %d), want 4", snap.SchemaVersion, freshkeys.PolicySnapshotSchemaVersion)
	}
	if snap.GlobalTraffic == nil || snap.GlobalTraffic.QueueMaxDepth != 256 || snap.GlobalTraffic.QueueTimeoutMs != 10_000 {
		t.Fatalf("GlobalTraffic = %+v", snap.GlobalTraffic)
	}
	if snap.GlobalAccess == nil || snap.GlobalAccess.ScheduleAccess == nil || snap.GlobalAccess.AnomalyIPBan == nil {
		t.Fatalf("GlobalAccess = %+v", snap.GlobalAccess)
	}
	if snap.GlobalAccess.ScheduleAccess.RuleID != string(rGSched) || snap.GlobalAccess.ScheduleAccess.Timezone != "Asia/Tokyo" {
		t.Fatalf("GlobalAccess.ScheduleAccess = %+v", snap.GlobalAccess.ScheduleAccess)
	}
	if snap.GlobalAccess.AnomalyIPBan.RuleID != string(rGBan) || !snap.GlobalAccess.AnomalyIPBan.Enabled || !slices.Equal(snap.GlobalAccess.AnomalyIPBan.ExemptCIDRs, []string{"10.0.0.0/8"}) {
		t.Fatalf("GlobalAccess.AnomalyIPBan = %+v", snap.GlobalAccess.AnomalyIPBan)
	}

	keySnap := findSnapshotKey(t, snap, string(createdKey.Key.ID))
	if keySnap.Traffic == nil || keySnap.Traffic.QueueMaxDepth != 16 || keySnap.Traffic.QueueTimeoutMs != 3_500 {
		t.Fatalf("keySnap.Traffic = %+v", keySnap.Traffic)
	}
	if keySnap.ScheduleAccess == nil || keySnap.ScheduleAccess.RuleID != string(rKeySched) || keySnap.ScheduleAccess.Mode != "denylist" || len(keySnap.ScheduleAccess.Windows) != 1 {
		t.Fatalf("keySnap.ScheduleAccess = %+v", keySnap.ScheduleAccess)
	}

	// Verify runtime GlobalTrafficLimits validation rejects invalid queue combos and merges valid overrides.
	if err := keySvc.SetGlobalTrafficLimits(freshkeys.GlobalTrafficLimits{
		MaxConcurrentRequests: 100,
		QueueMaxDepth:         10,
	}); err == nil {
		t.Fatal("expected SetGlobalTrafficLimits to reject unpaired QueueMaxDepth")
	}
	if err := keySvc.SetGlobalTrafficLimits(freshkeys.GlobalTrafficLimits{
		MaxConcurrentRequests: 200,
		QueueMaxDepth:         1024,
		QueueTimeoutMs:        15_000,
	}); err != nil {
		t.Fatalf("SetGlobalTrafficLimits valid override: %v", err)
	}
	snap2, err := keySvc.BuildPolicySnapshot(ctx, "inst-5b", "gen-5b")
	if err != nil {
		t.Fatalf("BuildPolicySnapshot 2: %v", err)
	}
	if snap2.GlobalTraffic == nil || snap2.GlobalTraffic.QueueMaxDepth != 1024 || snap2.GlobalTraffic.QueueTimeoutMs != 15_000 {
		t.Fatalf("merged override GlobalTraffic = %+v", snap2.GlobalTraffic)
	}
}
