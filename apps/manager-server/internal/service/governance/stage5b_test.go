package governance_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/governance"
)

func TestStage5BPolicyGlobalAndEffectivePolicyServiceFlows(t *testing.T) {
	ctx := context.Background()
	_, keys, svc, nowMS := openGovernanceTestEnv(t)

	// 1. Policy with TR-07 queue + AC-06 scheduleAccess auto-generates RuleIDs and normalizes days/timezone.
	created, err := svc.CreatePolicy(ctx, governance.CreatePolicyRequest{
		Name: "Stage 5B Policy",
		Traffic: &governance.TrafficInput{
			MaxConcurrent:  4,
			QueueMaxDepth:  32,
			QueueTimeoutMs: 5_000,
		},
		ScheduleAccess: &governance.ScheduleAccessInput{
			Mode:     " AllowList ",
			Timezone: " Asia/Shanghai ",
			Windows: []governance.ScheduleWindowInput{
				{Days: []int{5, 1, 3, 1}, StartMinute: 540, EndMinute: 1080},
				{Days: []int{6}, StartMinute: 1320, EndMinute: 360},
			},
		},
	})
	if err != nil {
		t.Fatalf("CreatePolicy Stage 5B: %v", err)
	}
	if created.Traffic == nil || created.Traffic.QueueMaxDepth != 32 || created.Traffic.QueueTimeoutMs != 5_000 || created.Traffic.ConcurrencyRuleID == "" {
		t.Fatalf("created traffic = %+v", created.Traffic)
	}
	if created.ScheduleAccess == nil || created.ScheduleAccess.RuleID == "" || created.ScheduleAccess.Timezone != "Asia/Shanghai" {
		t.Fatalf("created scheduleAccess = %+v", created.ScheduleAccess)
	}
	if !slices.Equal(created.ScheduleAccess.Windows[0].Days, []int{1, 3, 5}) {
		t.Fatalf("normalized schedule days = %v", created.ScheduleAccess.Windows[0].Days)
	}
	origSchedRuleID := created.ScheduleAccess.RuleID

	// 2. Updating policy omitting scheduleAccess.ruleId preserves existing RuleID.
	*nowMS += 1000
	updated, err := svc.UpdatePolicy(ctx, string(created.ID), governance.UpdatePolicyRequest{
		ExpectedRevision: created.Revision,
		Name:             "Stage 5B Policy Updated",
		Traffic: &governance.TrafficInput{
			MaxConcurrent:  6,
			QueueMaxDepth:  48,
			QueueTimeoutMs: 8_000,
		},
		ScheduleAccess: &governance.ScheduleAccessInput{
			Mode:     resourcepolicy.ScheduleAccessModeDenylist,
			Timezone: "UTC",
			Windows:  []governance.ScheduleWindowInput{{Days: []int{0}, StartMinute: 0, EndMinute: 1440}},
		},
	})
	if err != nil {
		t.Fatalf("UpdatePolicy preserve schedule ruleId: %v", err)
	}
	if updated.ScheduleAccess == nil || updated.ScheduleAccess.RuleID != origSchedRuleID {
		t.Fatalf("expected preserved schedule ruleId %s, got %+v", origSchedRuleID, updated.ScheduleAccess)
	}

	// 3. Invalid queue (missing concurrency) and invalid timezone ("Local") return ErrInvalidInput.
	if _, err := svc.CreatePolicy(ctx, governance.CreatePolicyRequest{
		Name:    "Bad Queue",
		Traffic: &governance.TrafficInput{RPM: 60, QueueMaxDepth: 10, QueueTimeoutMs: 1000},
	}); !errors.Is(err, governance.ErrInvalidInput) {
		t.Fatalf("queue without concurrency err = %v, want ErrInvalidInput", err)
	}
	if _, err := svc.CreatePolicy(ctx, governance.CreatePolicyRequest{
		Name: "Bad TZ",
		ScheduleAccess: &governance.ScheduleAccessInput{
			Mode:     resourcepolicy.ScheduleAccessModeAllowlist,
			Timezone: "Local",
			Windows:  []governance.ScheduleWindowInput{{Days: []int{1}, StartMinute: 0, EndMinute: 60}},
		},
	}); !errors.Is(err, governance.ErrInvalidInput) {
		t.Fatalf("Local timezone err = %v, want ErrInvalidInput", err)
	}

	// 4. Bind to key and inspect GetKeyEffectivePolicy projection.
	reqID, _ := identity.NewAPIKeyID()
	createdKey, _, err := keys.CreateNamed(ctx, string(reqID), "Stage 5B Key")
	if err != nil {
		t.Fatalf("CreateNamed: %v", err)
	}
	if _, err := svc.BindKeyPolicy(ctx, string(createdKey.Key.ID), governance.BindKeyPolicyRequest{
		PolicyID: updated.ID,
	}); err != nil {
		t.Fatalf("BindKeyPolicy: %v", err)
	}
	eff, err := svc.GetKeyEffectivePolicy(ctx, createdKey.Key.ID, *nowMS)
	if err != nil {
		t.Fatalf("GetKeyEffectivePolicy: %v", err)
	}
	if eff.Traffic == nil || eff.Traffic.QueueMaxDepth != 48 || eff.Traffic.QueueTimeoutMs != 8_000 {
		t.Fatalf("effective traffic = %+v", eff.Traffic)
	}
	if eff.ScheduleAccess == nil || eff.ScheduleAccess.RuleID != origSchedRuleID || eff.ScheduleAccess.Timezone != "UTC" {
		t.Fatalf("effective scheduleAccess = %+v", eff.ScheduleAccess)
	}

	// 5. Global config with ScheduleAccess, AnomalyIPBan, and global queue + RuleID preservation across update.
	g1, err := svc.UpdateGlobalConfig(ctx, governance.UpdateGlobalConfigRequest{
		GlobalAccess: &governance.GlobalAccessInput{
			ScheduleAccess: &governance.ScheduleAccessInput{
				Mode:     resourcepolicy.ScheduleAccessModeAllowlist,
				Timezone: "America/New_York",
				Windows:  []governance.ScheduleWindowInput{{Days: []int{4, 2}, StartMinute: 540, EndMinute: 1020}},
			},
			AnomalyIPBan: &governance.AnomalyIPBanInput{
				Enabled:            true,
				FailureThreshold:   15,
				WindowSeconds:      60,
				BanDurationSeconds: 600,
				MaxTrackedIPs:      256,
				ExemptCIDRs:        []string{" 10.0.0.9/8 ", "::ffff:127.0.0.1"},
			},
		},
		GlobalTraffic: &resourcepolicy.GlobalTrafficSpec{
			MaxConcurrentRequests: 128,
			QueueMaxDepth:         512,
			QueueTimeoutMs:        12_000,
		},
	})
	if err != nil {
		t.Fatalf("UpdateGlobalConfig 1: %v", err)
	}
	if g1.GlobalAccess == nil || g1.GlobalAccess.ScheduleAccess == nil || g1.GlobalAccess.AnomalyIPBan == nil {
		t.Fatalf("g1 GlobalAccess = %+v", g1.GlobalAccess)
	}
	origGlobalSchedID := g1.GlobalAccess.ScheduleAccess.RuleID
	origGlobalBanID := g1.GlobalAccess.AnomalyIPBan.RuleID
	if origGlobalSchedID == "" || origGlobalBanID == "" || origGlobalSchedID == origGlobalBanID {
		t.Fatalf("unexpected generated global ruleIds: sched=%q ban=%q", origGlobalSchedID, origGlobalBanID)
	}
	if !slices.Equal(g1.GlobalAccess.AnomalyIPBan.ExemptCIDRs, []string{"10.0.0.0/8", "127.0.0.1"}) {
		t.Fatalf("normalized global exemptCidrs = %v", g1.GlobalAccess.AnomalyIPBan.ExemptCIDRs)
	}

	// Second update omitting RuleIDs preserves both global RuleIDs.
	rev2 := g1.Revision
	*nowMS += 1000
	g2, err := svc.UpdateGlobalConfig(ctx, governance.UpdateGlobalConfigRequest{
		ExpectedRevision: &rev2,
		GlobalAccess: &governance.GlobalAccessInput{
			ScheduleAccess: &governance.ScheduleAccessInput{
				Mode:     resourcepolicy.ScheduleAccessModeAllowlist,
				Timezone: "UTC",
				Windows:  []governance.ScheduleWindowInput{{Days: []int{1, 2, 3}, StartMinute: 0, EndMinute: 1440}},
			},
			AnomalyIPBan: &governance.AnomalyIPBanInput{
				Enabled:            false,
				FailureThreshold:   20,
				WindowSeconds:      120,
				BanDurationSeconds: 300,
			},
		},
		GlobalTraffic: &resourcepolicy.GlobalTrafficSpec{
			IPMaxConcurrent: 16,
			QueueMaxDepth:   256,
			QueueTimeoutMs:  6_000,
		},
	})
	if err != nil {
		t.Fatalf("UpdateGlobalConfig 2: %v", err)
	}
	if g2.GlobalAccess.ScheduleAccess.RuleID != origGlobalSchedID || g2.GlobalAccess.AnomalyIPBan.RuleID != origGlobalBanID {
		t.Fatalf("expected preserved global ruleIds (%s, %s), got (%s, %s)",
			origGlobalSchedID, origGlobalBanID,
			g2.GlobalAccess.ScheduleAccess.RuleID, g2.GlobalAccess.AnomalyIPBan.RuleID)
	}
}
