package freshkeys_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/adapters/sqlite/policystore"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/application/quotaevaluation"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	repo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/freshkeys"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/security"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/freshkeys"
)

func TestStage4PolicySnapshotFullContractAndTimeDrivenRecovery(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "stage4_snap.sqlite"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer db.Close()
	if err := sqlite.Migrate(db); err != nil {
		t.Fatalf("sqlite.Migrate: %v", err)
	}

	nowMS := int64(1_760_000_000_000)
	freshnessSnap := freshkeys.UsageFreshnessSnapshot{
		Present:           true,
		Phase:             "running",
		MaxFreshnessLagMS: 60_000,
	}

	protector, err := security.NewProtector([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("NewProtector: %v", err)
	}
	keySvc := freshkeys.New(
		repo.New(db),
		protector,
		freshkeys.WithClock(func() int64 { return nowMS }),
		freshkeys.WithFreshnessProbe(func(context.Context) freshkeys.UsageFreshnessSnapshot {
			snap := freshnessSnap
			if snap.Phase == "running" && snap.LastSuccessfulPollAt == 0 {
				snap.LastSuccessfulPollAt = nowMS
			}
			return snap
		}),
	)
	policies := policystore.New(db)

	setProjectionReady(t, db, 0)
	setMetaValue(t, db, "fresh_usage_collection_started_at_ms", "1759999000000")

	reqID1, _ := identity.NewAPIKeyID()
	kBornAfter, _, err := keySvc.CreateNamed(ctx, string(reqID1), "Native Key")
	if err != nil {
		t.Fatalf("CreateNamed kBornAfter: %v", err)
	}
	reqID2, _ := identity.NewAPIKeyID()
	kMember2, _, err := keySvc.CreateNamed(ctx, string(reqID2), "Pool Member 2")
	if err != nil {
		t.Fatalf("CreateNamed kMember2: %v", err)
	}

	// Global config persisted in SQLite + merged with runtime override.
	globalIPRule := resourcepolicy.RuleID("aaaa0000000000000000000000000001")
	globalEPRule := resourcepolicy.RuleID("aaaa0000000000000000000000000002")
	if _, err := policies.UpdateGlobalConfig(ctx, resourcepolicy.GlobalGovernanceConfig{
		GlobalAccess: &resourcepolicy.GlobalAccessSpec{
			IPAccess: &resourcepolicy.IPAccessSpec{
				RuleID: globalIPRule,
				Mode:   resourcepolicy.IPAccessDenylist,
				CIDRs:  []string{"203.0.113.0/24"},
			},
			EndpointAccess: &resourcepolicy.EndpointAccessSpec{
				RuleID:                     globalEPRule,
				Mode:                       resourcepolicy.EndpointAccessDenylist,
				Protocols:                  []string{"cpa_special_ungoverned"},
				Endpoints:                  []string{"/v1/decisions"},
				DenyUngovernedSpecialPaths: true,
			},
		},
		GlobalTraffic: &resourcepolicy.GlobalTrafficSpec{
			GlobalRPS:        50,
			GlobalRPSBurst:   100,
			MaxWSConnections: 25,
			IPRPS:            10,
			IPRPSBurst:       20,
			IPMaxConcurrent:  4,
		},
		UpdatedAtMS: nowMS,
	}, nil, nowMS); err != nil {
		t.Fatalf("UpdateGlobalConfig: %v", err)
	}
	if err := keySvc.SetGlobalTrafficLimits(freshkeys.GlobalTrafficLimits{
		MaxConcurrentRequests: 256,
		InvalidKeyRPM:         30,
		InvalidKeyBurst:       5,
	}); err != nil {
		t.Fatalf("SetGlobalTrafficLimits: %v", err)
	}

	// Policy with IP ACL, Endpoint ACL, extended Traffic (modelLimits), hard first_use, and soft rolling rule.
	polID, err := resourcepolicy.ParsePolicyID("11111111111111111111111111111111")
	if err != nil {
		t.Fatalf("ParsePolicyID: %v", err)
	}
	dur60s := int64(60_000)
	dur1d := int64(86_400_000)
	softRuleID := resourcepolicy.RuleID("bbbb0000000000000000000000000001")
	hardFirstUseRuleID := resourcepolicy.RuleID("bbbb0000000000000000000000000002")
	keyIPRuleID := resourcepolicy.RuleID("bbbb0000000000000000000000000003")
	keyEPRuleID := resourcepolicy.RuleID("bbbb0000000000000000000000000004")
	modelLimitRuleID := resourcepolicy.RuleID("bbbb0000000000000000000000000005")
	wsRuleID := resourcepolicy.RuleID("bbbb0000000000000000000000000006")
	rpsRuleID := resourcepolicy.RuleID("bbbb0000000000000000000000000007")

	if err := policies.CreatePolicy(ctx, resourcepolicy.QuotaPolicy{
		ID:       polID,
		Name:     "stage4-key-policy",
		Revision: 1,
		State:    resourcepolicy.StateActive,
		PolicySpec: resourcepolicy.PolicySpec{
			Enforcement: resourcepolicy.EnforcementObserved,
			Action:      resourcepolicy.ActionNotify,
			IPAccess: &resourcepolicy.IPAccessSpec{
				RuleID: keyIPRuleID,
				Mode:   resourcepolicy.IPAccessAllowlist,
				CIDRs:  []string{"10.10.0.0/16"},
			},
			EndpointAccess: &resourcepolicy.EndpointAccessSpec{
				RuleID:                     keyEPRuleID,
				Mode:                       resourcepolicy.EndpointAccessAllowlist,
				Protocols:                  []string{"openai_chat", "openai_responses"},
				Endpoints:                  []string{"/v1/chat/completions"},
				DenyUngovernedSpecialPaths: true,
			},
			Traffic: &resourcepolicy.TrafficSpec{
				RPS:                 5,
				RPSBurst:            10,
				RPSRuleID:           rpsRuleID,
				MaxWSConnections:    3,
				WSConnectionsRuleID: wsRuleID,
				ModelLimits: []resourcepolicy.ModelTrafficSpec{
					{
						RuleID:        modelLimitRuleID,
						Model:         "gpt-4o",
						RPM:           20,
						Burst:         20,
						RPS:           2,
						RPSBurst:      4,
						MaxConcurrent: 2,
					},
				},
			},
			Rules: []resourcepolicy.QuotaRule{
				{
					ID:            softRuleID,
					Metric:        resourcepolicy.MetricToken,
					Enforcement:   resourcepolicy.EnforcementSoft,
					Action:        resourcepolicy.ActionReject,
					Durability:    resourcepolicy.DurabilityNone,
					LimitValue:    1000,
					ModelSelector: "gpt-4o",
					Window: resourcepolicy.WindowSpec{
						Kind:       resourcepolicy.WindowRolling,
						DurationMS: &dur60s,
					},
				},
				{
					ID:            hardFirstUseRuleID,
					Metric:        resourcepolicy.MetricRequest,
					Enforcement:   resourcepolicy.EnforcementHard,
					Action:        resourcepolicy.ActionReject,
					Durability:    resourcepolicy.DurabilityCrashDurable,
					LimitValue:    50,
					ModelSelector: "gpt-4o",
					Window: resourcepolicy.WindowSpec{
						Kind:       resourcepolicy.WindowFirstUse,
						DurationMS: &dur1d,
					},
				},
			},
		},
		CreatedAtMS: nowMS,
		UpdatedAtMS: nowMS,
	}); err != nil {
		t.Fatalf("CreatePolicy: %v", err)
	}
	if _, err := policies.UpsertBinding(ctx, kBornAfter.Key.ID, polID, true, nowMS); err != nil {
		t.Fatalf("UpsertBinding: %v", err)
	}

	// Shared pool across both keys with hard + soft rules.
	poolID, err := resourcepolicy.ParsePoolID("22222222222222222222222222222222")
	if err != nil {
		t.Fatalf("ParsePoolID: %v", err)
	}
	poolHardID := resourcepolicy.RuleID("cccc0000000000000000000000000001")
	poolSoftID := resourcepolicy.RuleID("cccc0000000000000000000000000002")
	if err := policies.CreatePool(ctx, resourcepolicy.SharedQuotaPool{
		ID:       poolID,
		Name:     "team-pool",
		Revision: 1,
		State:    resourcepolicy.StateActive,
		Rules: []resourcepolicy.QuotaRule{
			{
				ID:          poolHardID,
				Metric:      resourcepolicy.MetricRequest,
				Enforcement: resourcepolicy.EnforcementHard,
				Action:      resourcepolicy.ActionReject,
				Durability:  resourcepolicy.DurabilityRuntimeLocal,
				LimitValue:  200,
				Window: resourcepolicy.WindowSpec{
					Kind: resourcepolicy.WindowLifetime,
				},
			},
			{
				ID:          poolSoftID,
				Metric:      resourcepolicy.MetricRequest,
				Enforcement: resourcepolicy.EnforcementSoft,
				Action:      resourcepolicy.ActionReject,
				Durability:  resourcepolicy.DurabilityNone,
				LimitValue:  2,
				Window: resourcepolicy.WindowSpec{
					Kind: resourcepolicy.WindowLifetime,
				},
			},
		},
		CreatedAtMS: nowMS,
		UpdatedAtMS: nowMS,
	}); err != nil {
		t.Fatalf("CreatePool: %v", err)
	}
	if _, _, err := policies.AddPoolMember(ctx, poolID, kBornAfter.Key.ID, nowMS); err != nil {
		t.Fatalf("AddPoolMember kBornAfter: %v", err)
	}
	if _, _, err := policies.AddPoolMember(ctx, poolID, kMember2.Key.ID, nowMS); err != nil {
		t.Fatalf("AddPoolMember kMember2: %v", err)
	}

	freshnessSnap = freshkeys.UsageFreshnessSnapshot{
		Present:           true,
		Phase:             "running",
		PendingItems:      0,
		MaxFreshnessLagMS: 60_000,
	}

	// Initially: no usage, native keys born after collection -> NO holds! firstUseAnchorMs == 0.
	snap0, err := keySvc.BuildPolicySnapshot(ctx, "inst-s4", "gen-s4")
	if err != nil {
		t.Fatalf("BuildPolicySnapshot initial: %v", err)
	}
	assertStrictSnapshotJSON(t, snap0)
	if snap0.SchemaVersion != freshkeys.PolicySnapshotSchemaVersion {
		t.Fatalf("SchemaVersion = %d, want %d", snap0.SchemaVersion, freshkeys.PolicySnapshotSchemaVersion)
	}
	if snap0.UsageWatermark == nil || snap0.UsageWatermark.State != quotaevaluation.WatermarkStateCurrent {
		t.Fatalf("UsageWatermark = %+v, want current", snap0.UsageWatermark)
	}
	if snap0.GlobalAccess == nil || snap0.GlobalAccess.IPAccess == nil || snap0.GlobalAccess.EndpointAccess == nil {
		t.Fatalf("GlobalAccess missing: %+v", snap0.GlobalAccess)
	}
	if snap0.GlobalTraffic == nil || snap0.GlobalTraffic.GlobalRPS != 50 || snap0.GlobalTraffic.MaxConcurrentRequests != 256 {
		t.Fatalf("merged GlobalTraffic unexpected: %+v", snap0.GlobalTraffic)
	}
	if len(snap0.Pools) != 1 || len(snap0.Pools[0].SoftQuota) != 0 || len(snap0.Pools[0].RequestQuota) != 1 {
		t.Fatalf("Pools unexpected: %+v", snap0.Pools)
	}
	key0 := findSnapshotKey(t, snap0, string(kBornAfter.Key.ID))
	if key0.SoftQuota != nil {
		t.Fatalf("expected no initial SoftQuota hold on native key born after collection, got %+v", key0.SoftQuota)
	}
	if key0.IPAccess == nil || key0.EndpointAccess == nil || len(key0.PoolIDs) != 1 || key0.PoolIDs[0] != string(poolID) {
		t.Fatalf("expected key0 ipAccess/endpointAccess/poolIds, got %+v", key0)
	}
	if key0.Traffic == nil || len(key0.Traffic.ModelLimits) != 1 || key0.Traffic.MaxWSConnections != 3 {
		t.Fatalf("expected key0 extended traffic, got %+v", key0.Traffic)
	}
	if key0.RequestQuota == nil || len(key0.RequestQuota.Rules) != 1 || key0.RequestQuota.Rules[0].FirstUseAnchorMS != 0 {
		t.Fatalf("expected unanchored first_use hard rule, got %+v", key0.RequestQuota)
	}

	// Insert committed usage event on gpt-4o triggering key rolling soft hold AND pool lifetime hold AND first_use anchor!
	evt1TS := nowMS - 10_000
	insertUsageEvent(t, db, 1, kBornAfter.Key.ID, evt1TS, "gpt-4o", 700)
	insertUsageEvent(t, db, 2, kMember2.Key.ID, evt1TS+2_000, "gpt-4o", 500)
	insertUsageEvent(t, db, 3, kBornAfter.Key.ID, evt1TS+5_000, "gpt-4o", 600)
	setProjectionReady(t, db, 3)

	snap1, err := keySvc.BuildPolicySnapshot(ctx, "inst-s4", "gen-s4")
	if err != nil {
		t.Fatalf("BuildPolicySnapshot with holds: %v", err)
	}
	assertStrictSnapshotJSON(t, snap1)
	key1 := findSnapshotKey(t, snap1, string(kBornAfter.Key.ID))
	// first_use anchor should be evt1TS (event 1 for kBornAfter on gpt-4o).
	if key1.RequestQuota == nil || key1.RequestQuota.Rules[0].FirstUseAnchorMS != evt1TS {
		t.Fatalf("firstUseAnchorMs = %v, want %d", key1.RequestQuota, evt1TS)
	}
	// Verify anchor persisted into gateway_quota_first_use_anchors.
	var storedAnchor int64
	if err := db.QueryRow(`select first_used_at_ms from gateway_quota_first_use_anchors where subject_type = 'key' and subject_id = ?`, string(kBornAfter.Key.ID)).Scan(&storedAnchor); err != nil || storedAnchor != evt1TS {
		t.Fatalf("stored first_use anchor = (%d, %v), want %d", storedAnchor, err, evt1TS)
	}

	// Key soft quota: event 1 (700) + event 3 (600) = 1300 >= 1000. Removing event 1 at evt1TS leaves 600 < 1000 -> resumesAtMs = evt1TS + 60_000!
	if key1.SoftQuota == nil || len(key1.SoftQuota.Holds) != 1 {
		t.Fatalf("expected 1 soft hold on key1, got %+v", key1.SoftQuota)
	}
	hold := key1.SoftQuota.Holds[0]
	if hold.State != "blocked" || hold.Reason != "soft_quota_exceeded" || hold.Used != 1300 || hold.ResumesAtMS != evt1TS+dur60s {
		t.Fatalf("unexpected key soft hold: %+v (want resumesAtMs=%d)", hold, evt1TS+dur60s)
	}
	// Pool lifetime soft quota: 3 requests across kBornAfter + kMember2 >= limit 2 -> blocked, resumesAtMs=0.
	if len(snap1.Pools) != 1 || len(snap1.Pools[0].SoftQuota) != 1 {
		t.Fatalf("expected 1 pool soft hold, got %+v", snap1.Pools)
	}
	poolHold := snap1.Pools[0].SoftQuota[0]
	if poolHold.State != "blocked" || poolHold.Used != 3 || poolHold.ResumesAtMS != 0 {
		t.Fatalf("unexpected pool hold: %+v", poolHold)
	}

	// Lower-bound exceedance invariant: disconnect collector -> key hold STILL "blocked" (with resumesAtMs=0!).
	freshnessSnap.Phase = "stopped"
	snapDisconnected, err := keySvc.BuildPolicySnapshot(ctx, "inst-s4", "gen-s4")
	if err != nil {
		t.Fatalf("BuildPolicySnapshot disconnected: %v", err)
	}
	assertStrictSnapshotJSON(t, snapDisconnected)
	keyDisc := findSnapshotKey(t, snapDisconnected, string(kBornAfter.Key.ID))
	if keyDisc.SoftQuota == nil || len(keyDisc.SoftQuota.Holds) != 1 ||
		keyDisc.SoftQuota.Holds[0].State != "blocked" || keyDisc.SoftQuota.Holds[0].ResumesAtMS != 0 {
		t.Fatalf("expected lower-bound blocked with resumesAtMs=0 under disconnected collector, got %+v", keyDisc.SoftQuota)
	}

	// Advance time past evt1TS + 60_000 (recovery time) with healthy collector -> rolling hold clears automatically with zero new events!
	freshnessSnap.Phase = "running"
	nowMS = evt1TS + dur60s
	snapRecovered, err := keySvc.BuildPolicySnapshot(ctx, "inst-s4", "gen-s4")
	if err != nil {
		t.Fatalf("BuildPolicySnapshot after recovery: %v", err)
	}
	assertStrictSnapshotJSON(t, snapRecovered)
	keyRec := findSnapshotKey(t, snapRecovered, string(kBornAfter.Key.ID))
	if keyRec.SoftQuota != nil {
		t.Fatalf("expected rolling soft hold to auto-recover at resumesAtMs, got %+v", keyRec.SoftQuota)
	}

	// If collector fails while under limit (used=600 < 1000) -> coverage_blocked!
	freshnessSnap.Phase = "error"
	snapCovBlocked, err := keySvc.BuildPolicySnapshot(ctx, "inst-s4", "gen-s4")
	if err != nil {
		t.Fatalf("BuildPolicySnapshot coverage_blocked: %v", err)
	}
	assertStrictSnapshotJSON(t, snapCovBlocked)
	keyCov := findSnapshotKey(t, snapCovBlocked, string(kBornAfter.Key.ID))
	if keyCov.SoftQuota == nil || len(keyCov.SoftQuota.Holds) != 1 ||
		keyCov.SoftQuota.Holds[0].State != "coverage_blocked" || keyCov.SoftQuota.Holds[0].ResumesAtMS != 0 {
		t.Fatalf("expected coverage_blocked under limit with error collector, got %+v", keyCov.SoftQuota)
	}
}

func setProjectionReady(t *testing.T, db *sql.DB, lastProcessed int64) {
	t.Helper()
	if _, err := db.Exec(`update gateway_usage_identity_projection_state set status = 'ready', last_processed_event_id = ? where state_name = 'canonical_identity_v1'`, lastProcessed); err != nil {
		t.Fatalf("setProjectionReady: %v", err)
	}
}

func setMetaValue(t *testing.T, db *sql.DB, key, val string) {
	t.Helper()
	if _, err := db.Exec(`insert into settings (key, value, updated_at_ms) values (?, ?, 1) on conflict(key) do update set value = excluded.value, updated_at_ms = excluded.updated_at_ms`, key, val); err != nil {
		t.Fatalf("setMetaValue(%s): %v", key, err)
	}
}

func insertUsageEvent(t *testing.T, db *sql.DB, id int64, keyID identity.APIKeyID, tsMS int64, model string, tokens int64) {
	sum := sha256.Sum256([]byte(fmt.Sprintf("s4-ev-%d-%s-%d", id, keyID, tsMS)))
	evHash := hex.EncodeToString(sum[:])
	if _, err := db.Exec(`insert into usage_events (id, event_hash, timestamp_ms, timestamp, model, requested_model, total_tokens, failed, created_at_ms)
		values (?, ?, ?, '2026-01-01T00:00:00Z', ?, ?, ?, 0, ?)`, id, evHash, tsMS, model, model, tokens, tsMS); err != nil {
		t.Fatalf("insert usage_events: %v", err)
	}
	if _, err := db.Exec(`insert into gateway_usage_identity_projection_v1
		(usage_event_id, event_hash, evidence_timestamp_ms, api_key_state, api_key_id, credential_state, schema_version, projected_at_ms)
		values (?, ?, ?, 'mapped', ?, 'unknown', 1, ?)`, id, evHash, tsMS, string(keyID), tsMS+1); err != nil {
		t.Fatalf("insert gateway_usage_identity_projection_v1: %v", err)
	}
}

func findSnapshotKey(t *testing.T, snap freshkeys.PolicySnapshot, keyID string) freshkeys.PolicySnapshotKey {
	t.Helper()
	for _, k := range snap.Keys {
		if k.KeyID == keyID {
			return k
		}
	}
	t.Fatalf("key %s not found in PolicySnapshot (%d keys)", keyID, len(snap.Keys))
	return freshkeys.PolicySnapshotKey{}
}

func assertStrictSnapshotJSON(t *testing.T, snap freshkeys.PolicySnapshot) {
	t.Helper()
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal PolicySnapshot: %v", err)
	}
	var decoded freshkeys.PolicySnapshot
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&decoded); err != nil {
		t.Fatalf("strict decode PolicySnapshot failed: %v\npayload=%s", err, string(raw))
	}
}

func TestStage4FirstUseAnchorNeverPersistedAcrossConsecutiveSnapshotsUnderIncompleteCoverageAndLowerBoundMissingSource(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "stage4_first_use_gap.sqlite"))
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
	reqID, _ := identity.NewAPIKeyID()
	created, _, err := keySvc.CreateNamed(ctx, string(reqID), "Gap FirstUse Key")
	if err != nil {
		t.Fatalf("CreateNamed: %v", err)
	}

	polID, _ := resourcepolicy.NewPolicyID()
	rFirstID, _ := resourcepolicy.NewRuleID()
	dur1d := int64(86_400_000)
	if err := policies.CreatePolicy(ctx, resourcepolicy.QuotaPolicy{
		ID:       polID,
		Name:     "first-use-gap-policy",
		Revision: 1,
		State:    resourcepolicy.StateActive,
		PolicySpec: resourcepolicy.PolicySpec{
			Enforcement: resourcepolicy.EnforcementObserved,
			Action:      resourcepolicy.ActionNotify,
			Rules: []resourcepolicy.QuotaRule{{
				ID: rFirstID, Metric: resourcepolicy.MetricToken, Enforcement: resourcepolicy.EnforcementSoft,
				Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone,
				LimitValue: 1000, ModelSelector: "gpt-4o",
				Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowFirstUse, DurationMS: &dur1d},
			}},
		},
		CreatedAtMS: nowMS,
		UpdatedAtMS: nowMS,
	}); err != nil {
		t.Fatalf("CreatePolicy: %v", err)
	}
	if _, err := policies.UpsertBinding(ctx, created.Key.ID, polID, true, nowMS); err != nil {
		t.Fatalf("UpsertBinding: %v", err)
	}

	// Archive deletion strictly BEFORE event 1 (evtTS = nowMS - 10s; archive gap at nowMS - 2d).
	archiveTS := nowMS - 2*dur1d
	if _, err := db.Exec(`insert into usage_archive_deleted_coverage_daily (utc_day, deleted_event_count, min_timestamp_ms, max_timestamp_ms) values (?, 2, ?, ?)`,
		archiveTS/dur1d, archiveTS, archiveTS+1000); err != nil {
		t.Fatalf("insert archive deleted coverage: %v", err)
	}
	insertUsageEvent(t, db, 1, created.Key.ID, nowMS-10_000, "gpt-4o", 400)
	setProjectionReady(t, db, 1)

	// Two consecutive BuildPolicySnapshot calls: anchor MUST NOT be persisted and BOTH snapshots stay coverage_blocked.
	for callIdx := range 2 {
		snap, err := keySvc.BuildPolicySnapshot(ctx, "inst-gap", "gen-gap")
		if err != nil {
			t.Fatalf("BuildPolicySnapshot #%d: %v", callIdx+1, err)
		}
		assertStrictSnapshotJSON(t, snap)
		var anchorCount int
		if err := db.QueryRow(`select count(*) from gateway_quota_first_use_anchors`).Scan(&anchorCount); err != nil {
			t.Fatal(err)
		}
		if anchorCount != 0 {
			t.Fatalf("call #%d: gateway_quota_first_use_anchors count = %d, want 0", callIdx+1, anchorCount)
		}
		k := findSnapshotKey(t, snap, string(created.Key.ID))
		if k.SoftQuota == nil || len(k.SoftQuota.Holds) != 1 ||
			k.SoftQuota.Holds[0].State != "coverage_blocked" || k.SoftQuota.Holds[0].CoverageStatus != "incomplete" || k.SoftQuota.Holds[0].ResumesAtMS != 0 {
			t.Fatalf("call #%d: unexpected SoftQuota hold = %+v", callIdx+1, k.SoftQuota)
		}
	}

	// Clear archive gap, add committed event 2 pushing total to 1200 >= 1000 AND an orphan projection row 3 (ErrSourceIncomplete):
	// proven lower bound >= 1000 MUST emit state="blocked" (coverageStatus="incomplete", resumesAtMs=0).
	if _, err := db.Exec(`delete from usage_archive_deleted_coverage_daily`); err != nil {
		t.Fatal(err)
	}
	insertUsageEvent(t, db, 2, created.Key.ID, nowMS-5_000, "gpt-4o", 800)
	hOrphan := sha256.Sum256([]byte("orphan-ev-3"))
	if _, err := db.Exec(`insert into gateway_usage_identity_projection_v1
		(usage_event_id, event_hash, evidence_timestamp_ms, api_key_state, api_key_id, credential_state, schema_version, projected_at_ms)
		values (3, ?, ?, 'mapped', ?, 'unknown', 1, ?)`, hex.EncodeToString(hOrphan[:]), nowMS-2_000, string(created.Key.ID), nowMS-1_000); err != nil {
		t.Fatal(err)
	}
	setProjectionReady(t, db, 3)

	snapMissing, err := keySvc.BuildPolicySnapshot(ctx, "inst-gap", "gen-gap")
	if err != nil {
		t.Fatalf("BuildPolicySnapshot missing source over limit: %v", err)
	}
	assertStrictSnapshotJSON(t, snapMissing)
	kMissing := findSnapshotKey(t, snapMissing, string(created.Key.ID))
	if kMissing.SoftQuota == nil || len(kMissing.SoftQuota.Holds) != 1 {
		t.Fatalf("expected 1 soft hold under missing source, got %+v", kMissing.SoftQuota)
	}
	hold := kMissing.SoftQuota.Holds[0]
	if hold.State != "blocked" || hold.Reason != "soft_quota_exceeded" || hold.CoverageStatus != "incomplete" || hold.Used != 1200 || hold.ResumesAtMS != 0 {
		t.Fatalf("unexpected missing-source lower-bound hold: %+v", hold)
	}
}

func TestStage4PolicySnapshotV3JSONTagParity(t *testing.T) {
	t.Parallel()

	checkRaw := func(name string, v any, want string) {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("%s marshal: %v", name, err)
		}
		if string(b) != want {
			t.Fatalf("%s JSON = %s, want %s", name, string(b), want)
		}
	}

	checkRaw("UsageWatermark", freshkeys.UsageWatermark{
		State: "fresh",
	}, `{"state":"fresh","evaluatedAtMs":0}`)

	checkRaw("PolicySnapshotKeyIPAccess", freshkeys.PolicySnapshotKeyIPAccess{
		RuleID: "11111111111111111111111111111111",
		Mode:   "allowlist",
		CIDRs:  []string{"10.0.0.0/8"},
	}, `{"policyId":"","policyRevision":0,"ruleId":"11111111111111111111111111111111","mode":"allowlist","cidrs":["10.0.0.0/8"]}`)

	checkRaw("PolicySnapshotKeyEndpointAccess", freshkeys.PolicySnapshotKeyEndpointAccess{
		RuleID: "11111111111111111111111111111111",
		Mode:   "allowlist",
	}, `{"policyId":"","policyRevision":0,"ruleId":"11111111111111111111111111111111","mode":"allowlist"}`)

	checkRaw("PolicySnapshotKeyRequestQuota", freshkeys.PolicySnapshotKeyRequestQuota{}, `{"policyId":"","policyRevision":0,"rules":null}`)

	checkRaw("PolicySnapshotKeySoftQuota", freshkeys.PolicySnapshotKeySoftQuota{}, `{"policyId":"","policyRevision":0}`)

	checkRaw("PolicySnapshotSoftHold", freshkeys.PolicySnapshotSoftHold{
		RuleID:         "11111111111111111111111111111111",
		Metric:         "token",
		State:          "coverage_blocked",
		Reason:         "",
		CoverageStatus: "unavailable",
		Limit:          100,
	}, `{"ruleId":"11111111111111111111111111111111","metric":"token","state":"coverage_blocked","reason":"","coverageStatus":"unavailable","limit":100}`)

	checkRaw("PolicySnapshotKeyModelAccess", freshkeys.PolicySnapshotKeyModelAccess{
		RuleID: "11111111111111111111111111111111",
		Mode:   "allowlist",
		Models: []string{"gpt-4o"},
	}, `{"policyId":"","policyRevision":0,"ruleId":"11111111111111111111111111111111","mode":"allowlist","models":["gpt-4o"],"denyReservedPrefixes":false}`)
}

func TestStage4HardFirstUseNeverPropagatesUnverifiedCandidateAnchor(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "stage4_hard_first_use.sqlite"))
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
		t.Fatal(err)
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
	setMetaValue(t, db, "fresh_usage_collection_started_at_ms", fmt.Sprintf("%d", nowMS-100_000))

	reqK1, _ := identity.NewAPIKeyID()
	k1, _, err := keySvc.CreateNamed(ctx, string(reqK1), "Key PreAnchor Gap")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`update gateway_api_key_identities set created_at_ms=? where id=?`, nowMS-90_000, string(k1.Key.ID)); err != nil {
		t.Fatal(err)
	}
	reqK2, _ := identity.NewAPIKeyID()
	k2, _, err := keySvc.CreateNamed(ctx, string(reqK2), "Key Clean Persisted")
	if err != nil {
		t.Fatal(err)
	}
	reqK3, _ := identity.NewAPIKeyID()
	k3, _, err := keySvc.CreateNamed(ctx, string(reqK3), "Key Blank Requested Model")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`update gateway_api_key_identities set created_at_ms=? where id=?`, nowMS-90_000, string(k3.Key.ID)); err != nil {
		t.Fatal(err)
	}
	dur1d := int64(86_400_000)
	polID, _ := resourcepolicy.NewPolicyID()
	keyHardRuleID, _ := resourcepolicy.NewRuleID()
	if err := policies.CreatePolicy(ctx, resourcepolicy.QuotaPolicy{
		ID:       polID,
		Name:     "hard-first-use-policy",
		Revision: 1,
		State:    resourcepolicy.StateActive,
		PolicySpec: resourcepolicy.PolicySpec{
			Enforcement: resourcepolicy.EnforcementObserved,
			Action:      resourcepolicy.ActionNotify,
			Rules: []resourcepolicy.QuotaRule{{
				ID: keyHardRuleID, Metric: resourcepolicy.MetricRequest,
				Enforcement: resourcepolicy.EnforcementHard, Action: resourcepolicy.ActionReject,
				Durability: resourcepolicy.DurabilityRuntimeLocal, LimitValue: 50,
				ModelSelector: "gpt-4o",
				Window:        resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowFirstUse, DurationMS: &dur1d},
			}},
		},
		CreatedAtMS: nowMS, UpdatedAtMS: nowMS,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := policies.UpsertBinding(ctx, k1.Key.ID, polID, true, nowMS); err != nil {
		t.Fatal(err)
	}
	if _, err := policies.UpsertBinding(ctx, k2.Key.ID, polID, true, nowMS); err != nil {
		t.Fatal(err)
	}
	if _, err := policies.UpsertBinding(ctx, k3.Key.ID, polID, true, nowMS); err != nil {
		t.Fatal(err)
	}
	poolGapID, _ := resourcepolicy.NewPoolID()
	poolGapRuleID, _ := resourcepolicy.NewRuleID()
	if err := policies.CreatePool(ctx, resourcepolicy.SharedQuotaPool{
		ID: poolGapID, Name: "hard-pool-gap", Revision: 1, State: resourcepolicy.StateActive,
		Rules: []resourcepolicy.QuotaRule{{
			ID: poolGapRuleID, Metric: resourcepolicy.MetricRequest,
			Enforcement: resourcepolicy.EnforcementHard, Action: resourcepolicy.ActionReject,
			Durability: resourcepolicy.DurabilityRuntimeLocal, LimitValue: 100,
			ModelSelector: "gpt-4o",
			Window:        resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowFirstUse, DurationMS: &dur1d},
		}},
		CreatedAtMS: nowMS, UpdatedAtMS: nowMS,
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := policies.AddPoolMember(ctx, poolGapID, k1.Key.ID, nowMS); err != nil {
		t.Fatal(err)
	}

	poolCleanID, _ := resourcepolicy.NewPoolID()
	poolCleanRuleID, _ := resourcepolicy.NewRuleID()
	if err := policies.CreatePool(ctx, resourcepolicy.SharedQuotaPool{
		ID: poolCleanID, Name: "hard-pool-clean", Revision: 1, State: resourcepolicy.StateActive,
		Rules: []resourcepolicy.QuotaRule{{
			ID: poolCleanRuleID, Metric: resourcepolicy.MetricRequest,
			Enforcement: resourcepolicy.EnforcementHard, Action: resourcepolicy.ActionReject,
			Durability: resourcepolicy.DurabilityRuntimeLocal, LimitValue: 100,
			ModelSelector: "gpt-4o",
			Window:        resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowFirstUse, DurationMS: &dur1d},
		}},
		CreatedAtMS: nowMS, UpdatedAtMS: nowMS,
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := policies.AddPoolMember(ctx, poolCleanID, k2.Key.ID, nowMS); err != nil {
		t.Fatal(err)
	}

	// Archive deletion before k1's candidate usage event + k2 has persisted anchors.
	if _, err := db.Exec(`insert into usage_archive_deleted_coverage_daily (utc_day, deleted_event_count, min_timestamp_ms, max_timestamp_ms) values (?, 1, ?, ?)`,
		(nowMS-50_000)/dur1d, nowMS-50_000, nowMS-40_000); err != nil {
		t.Fatal(err)
	}
	insertUsageEvent(t, db, 1, k1.Key.ID, nowMS-5_000, "gpt-4o", 100)
	insertUsageEvent(t, db, 2, k3.Key.ID, nowMS-8_000, "", 100)
	insertUsageEvent(t, db, 3, k3.Key.ID, nowMS-4_000, "gpt-4o", 100)
	setProjectionReady(t, db, 3)
	persistedKeyAnchor := nowMS - 12_000
	persistedPoolAnchor := nowMS - 11_000
	if _, err := policies.EnsureFirstUseAnchor(ctx, "key", string(k2.Key.ID), "model:gpt-4o", persistedKeyAnchor, nowMS); err != nil {
		t.Fatal(err)
	}
	if _, err := policies.EnsureFirstUseAnchor(ctx, "pool", string(poolCleanID), "model:gpt-4o", persistedPoolAnchor, nowMS); err != nil {
		t.Fatal(err)
	}

	snap, err := keySvc.BuildPolicySnapshot(ctx, "inst-hard", "gen-hard")
	if err != nil {
		t.Fatalf("BuildPolicySnapshot: %v", err)
	}
	assertStrictSnapshotJSON(t, snap)

	// Unverified k1 & poolGap MUST emit FirstUseAnchorMS=0 and NEVER persist the unverified candidate!
	sk1 := findSnapshotKey(t, snap, string(k1.Key.ID))
	if sk1.RequestQuota == nil || len(sk1.RequestQuota.Rules) != 1 || sk1.RequestQuota.Rules[0].FirstUseAnchorMS != 0 {
		t.Fatalf("k1 unverified hard first_use anchor = %+v, want FirstUseAnchorMS=0", sk1.RequestQuota)
	}
	sk2 := findSnapshotKey(t, snap, string(k2.Key.ID))
	if sk2.RequestQuota == nil || len(sk2.RequestQuota.Rules) != 1 || sk2.RequestQuota.Rules[0].FirstUseAnchorMS != persistedKeyAnchor {
		t.Fatalf("k2 persisted hard first_use anchor = %+v, want %d", sk2.RequestQuota, persistedKeyAnchor)
	}
	sk3 := findSnapshotKey(t, snap, string(k3.Key.ID))
	if sk3.RequestQuota == nil || len(sk3.RequestQuota.Rules) != 1 || sk3.RequestQuota.Rules[0].FirstUseAnchorMS != 0 {
		t.Fatalf("k3 blank-requested-model hard first_use anchor = %+v, want FirstUseAnchorMS=0", sk3.RequestQuota)
	}
	var gotPoolGap, gotPoolClean int64
	for _, p := range snap.Pools {
		if p.PoolID == string(poolGapID) {
			gotPoolGap = p.RequestQuota[0].FirstUseAnchorMS
		}
		if p.PoolID == string(poolCleanID) {
			gotPoolClean = p.RequestQuota[0].FirstUseAnchorMS
		}
	}
	if gotPoolGap != 0 {
		t.Fatalf("poolGap unverified hard first_use anchor = %d, want 0", gotPoolGap)
	}
	if gotPoolClean != persistedPoolAnchor {
		t.Fatalf("poolClean persisted hard first_use anchor = %d, want %d", gotPoolClean, persistedPoolAnchor)
	}
}

func TestStage4ConcurrentBuildPolicySnapshotAndBackfillRaceMatchesWinningAnchor(t *testing.T) {
	ctx := context.Background()
	for iter := range 10 {
		db, err := sqlite.Open(filepath.Join(t.TempDir(), fmt.Sprintf("race_%d.sqlite", iter)))
		if err != nil {
			t.Fatal(err)
		}
		if err := sqlite.Migrate(db); err != nil {
			db.Close()
			t.Fatal(err)
		}
		nowMS := int64(1_760_000_000_000)
		protector, _ := security.NewProtector([]byte("0123456789abcdef0123456789abcdef"))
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
		setMetaValue(t, db, "fresh_usage_collection_started_at_ms", fmt.Sprintf("%d", nowMS-100_000))

		reqK1, _ := identity.NewAPIKeyID()
		k1, _, err := keySvc.CreateNamed(ctx, string(reqK1), "Race Key")
		if err != nil {
			db.Close()
			t.Fatal(err)
		}

		dur10s := int64(10_000)
		polID, _ := resourcepolicy.NewPolicyID()
		hardID, _ := resourcepolicy.NewRuleID()
		softID, _ := resourcepolicy.NewRuleID()
		if err := policies.CreatePolicy(ctx, resourcepolicy.QuotaPolicy{
			ID: polID, Name: "race-policy", Revision: 1, State: resourcepolicy.StateActive,
			PolicySpec: resourcepolicy.PolicySpec{
				Enforcement: resourcepolicy.EnforcementObserved,
				Action:      resourcepolicy.ActionNotify,
				Rules: []resourcepolicy.QuotaRule{
					{
						ID: hardID, Metric: resourcepolicy.MetricRequest,
						Enforcement: resourcepolicy.EnforcementHard, Action: resourcepolicy.ActionReject,
						Durability: resourcepolicy.DurabilityRuntimeLocal, LimitValue: 50,
						ModelSelector: "gpt-4o",
						Window:        resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowFirstUse, DurationMS: &dur10s},
					},
					{
						ID: softID, Metric: resourcepolicy.MetricToken,
						Enforcement: resourcepolicy.EnforcementSoft, Action: resourcepolicy.ActionReject,
						Durability: resourcepolicy.DurabilityNone, LimitValue: 500,
						ModelSelector: "gpt-4o",
						Window:        resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowFirstUse, DurationMS: &dur10s},
					},
				},
			},
			CreatedAtMS: nowMS, UpdatedAtMS: nowMS,
		}); err != nil {
			db.Close()
			t.Fatal(err)
		}
		if _, err := policies.UpsertBinding(ctx, k1.Key.ID, polID, true, nowMS); err != nil {
			db.Close()
			t.Fatal(err)
		}
		// Usage event at nowMS-5_000 (tokens=600 > 500).
		// If DB anchor winner is nowMS-5_000: window=[nowMS-5000, nowMS+5000) is active & blocked!
		// If backfill wins with nowMS-20_000: window=[nowMS-20000, nowMS-10000) ALREADY EXPIRED before nowMS -> clear!
		eventTS := nowMS - 5_000
		backfillTS := nowMS - 20_000
		insertUsageEvent(t, db, 1, k1.Key.ID, eventTS, "gpt-4o", 600)
		setProjectionReady(t, db, 1)

		start := make(chan struct{})
		var wg sync.WaitGroup
		var snap freshkeys.PolicySnapshot
		var snapErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			snap, snapErr = keySvc.BuildPolicySnapshot(ctx, "inst-race", "gen-race")
		}()
		go func() {
			defer wg.Done()
			<-start
			_, _ = policies.EnsureFirstUseAnchor(ctx, "key", string(k1.Key.ID), "model:gpt-4o", backfillTS, nowMS)
		}()
		close(start)
		wg.Wait()
		if snapErr != nil {
			db.Close()
			t.Fatalf("iter %d BuildPolicySnapshot: %v", iter, snapErr)
		}

		var persisted int64
		if err := db.QueryRow(`select first_used_at_ms from gateway_quota_first_use_anchors where subject_type='key' and subject_id=? and basis='model:gpt-4o'`, string(k1.Key.ID)).Scan(&persisted); err != nil {
			db.Close()
			t.Fatalf("iter %d select anchor: %v", iter, err)
		}
		sk := findSnapshotKey(t, snap, string(k1.Key.ID))
		if sk.RequestQuota == nil || len(sk.RequestQuota.Rules) != 1 || sk.RequestQuota.Rules[0].FirstUseAnchorMS != persisted {
			db.Close()
			t.Fatalf("iter %d snapshot Hard anchor=%d != winning persisted=%d", iter, sk.RequestQuota.Rules[0].FirstUseAnchorMS, persisted)
		}
		wantBlocked := persisted == eventTS
		gotBlocked := sk.SoftQuota != nil && len(sk.SoftQuota.Holds) == 1 && sk.SoftQuota.Holds[0].State == "blocked"
		if gotBlocked != wantBlocked {
			db.Close()
			t.Fatalf("iter %d snapshot SoftQuota blocked=%v, want %v (persisted=%d, soft=%+v)", iter, gotBlocked, wantBlocked, persisted, sk.SoftQuota)
		}
		db.Close()
	}
}

func TestStage4SnapshotPoolEmptyJoinLeaveRejoinAndRevokedExclusion(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "stage4_pool_lifecycle.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := sqlite.Migrate(db); err != nil {
		t.Fatal(err)
	}

	nowMS := int64(1_760_000_000_000)
	protector, _ := security.NewProtector([]byte("0123456789abcdef0123456789abcdef"))
	r := repo.New(db)
	keySvc := freshkeys.New(
		r,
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
	setMetaValue(t, db, "fresh_usage_collection_started_at_ms", fmt.Sprintf("%d", nowMS-100_000))

	reqK1, _ := identity.NewAPIKeyID()
	k1, _, err := keySvc.CreateNamed(ctx, string(reqK1), "Live Member")
	if err != nil {
		t.Fatal(err)
	}
	reqRev, _ := identity.NewAPIKeyID()
	kRev, _, err := keySvc.CreateNamed(ctx, string(reqRev), "Revoked Member")
	if err != nil {
		t.Fatal(err)
	}
	poolID, _ := resourcepolicy.NewPoolID()
	poolSoftID, _ := resourcepolicy.NewRuleID()
	if err := policies.CreatePool(ctx, resourcepolicy.SharedQuotaPool{
		ID: poolID, Name: "empty-join-leave-rejoin", Revision: 1, State: resourcepolicy.StateActive,
		Rules: []resourcepolicy.QuotaRule{{
			ID: poolSoftID, Metric: resourcepolicy.MetricRequest,
			Enforcement: resourcepolicy.EnforcementSoft, Action: resourcepolicy.ActionReject,
			Durability: resourcepolicy.DurabilityNone, LimitValue: 1,
			Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowLifetime},
		}},
		CreatedAtMS: nowMS, UpdatedAtMS: nowMS,
	}); err != nil {
		t.Fatal(err)
	}
	insertUsageEvent(t, db, 1, k1.Key.ID, nowMS-5_000, "gpt-4o", 100)
	setProjectionReady(t, db, 1)

	// 1. Empty pool (0 live members) + stale revoked membership row -> live members empty.
	if _, _, err := policies.AddPoolMember(ctx, poolID, kRev.Key.ID, nowMS); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`update gateway_api_key_identities set lifecycle='superseded', created_at_ms=?, updated_at_ms=? where id=?`,
		nowMS-500_000, nowMS-10_000, string(kRev.Key.ID)); err != nil {
		t.Fatal(err)
	}
	snap0, err := keySvc.BuildPolicySnapshot(ctx, "inst-pool", "gen-pool")
	if err != nil {
		t.Fatal(err)
	}
	// Empty pool with CollectionStartedAtMS > 0 has minCreated=0 < CollectionStartedAtMS -> coverage_blocked (collection_started_after_window), NOT poisoned by kRev!
	if len(snap0.Pools) != 1 || len(snap0.Pools[0].SoftQuota) != 1 ||
		snap0.Pools[0].SoftQuota[0].State != "coverage_blocked" || snap0.Pools[0].SoftQuota[0].Reason != "collection_started_after_window" {
		t.Fatalf("empty/revoked-only pool SoftQuota = %+v, want coverage_blocked(collection_started_after_window)", snap0.Pools)
	}

	// 2. First live member k1 joins -> SoftQuota reflects k1's committed usage (blocked used=1 >= limit=1).
	if _, _, err := policies.AddPoolMember(ctx, poolID, k1.Key.ID, nowMS); err != nil {
		t.Fatal(err)
	}
	snapJoin, err := keySvc.BuildPolicySnapshot(ctx, "inst-pool", "gen-pool")
	if err != nil {
		t.Fatal(err)
	}
	if len(snapJoin.Pools[0].SoftQuota) != 1 || snapJoin.Pools[0].SoftQuota[0].State != "blocked" || snapJoin.Pools[0].SoftQuota[0].Used != 1 {
		t.Fatalf("after k1 join SoftQuota = %+v, want blocked used=1", snapJoin.Pools[0].SoftQuota)
	}

	// 3. k1 joined at nowMS >= collectionStarted, spent 0 in-pool, and left at nowMS ->
	// valid post-collection historical membership [nowMS, nowMS+1) with 0 in-pool spend (unblocked).
	if err := policies.RemovePoolMember(ctx, poolID, k1.Key.ID, nowMS); err != nil {
		t.Fatal(err)
	}
	snapLeave, err := keySvc.BuildPolicySnapshot(ctx, "inst-pool", "gen-pool")
	if err != nil {
		t.Fatal(err)
	}
	if len(snapLeave.Pools) != 1 || len(snapLeave.Pools[0].SoftQuota) != 0 {
		t.Fatalf("after k1 leave SoftQuota = %+v, want empty (unblocked post-collection history with 0 in-pool spend)", snapLeave.Pools[0].SoftQuota)
	}

	// 4. k1 rejoins -> SoftQuota blocks again with used=1.
	if _, _, err := policies.AddPoolMember(ctx, poolID, k1.Key.ID, nowMS); err != nil {
		t.Fatal(err)
	}
	snapRejoin, err := keySvc.BuildPolicySnapshot(ctx, "inst-pool", "gen-pool")
	if err != nil {
		t.Fatal(err)
	}
	if len(snapRejoin.Pools[0].SoftQuota) != 1 || snapRejoin.Pools[0].SoftQuota[0].State != "blocked" || snapRejoin.Pools[0].SoftQuota[0].Used != 1 {
		t.Fatalf("after k1 rejoin SoftQuota = %+v, want blocked used=1", snapRejoin.Pools[0].SoftQuota)
	}
}

func TestStage4PublicationVersionStrictlyMonotonicOnSameRevision(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "stage4_pubver.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := sqlite.Migrate(db); err != nil {
		t.Fatal(err)
	}
	nowMS := int64(1_760_000_000_000)
	protector, _ := security.NewProtector([]byte("0123456789abcdef0123456789abcdef"))
	keySvc := freshkeys.New(repo.New(db), protector, freshkeys.WithClock(func() int64 { return nowMS }))

	s1, err := keySvc.BuildPolicySnapshot(ctx, "inst-pv", "gen-pv")
	if err != nil {
		t.Fatal(err)
	}
	s2, err := keySvc.BuildPolicySnapshot(ctx, "inst-pv", "gen-pv")
	if err != nil {
		t.Fatal(err)
	}
	s3, err := keySvc.BuildPolicySnapshot(ctx, "inst-pv", "gen-pv")
	if err != nil {
		t.Fatal(err)
	}
	if s1.Revision != s2.Revision || s2.Revision != s3.Revision {
		t.Fatalf("revisions changed unexpectedly: %d, %d, %d", s1.Revision, s2.Revision, s3.Revision)
	}
	if s1.PublicationVersion <= 0 || s2.PublicationVersion <= s1.PublicationVersion || s3.PublicationVersion <= s2.PublicationVersion {
		t.Fatalf("publicationVersion not strictly increasing: %d, %d, %d", s1.PublicationVersion, s2.PublicationVersion, s3.PublicationVersion)
	}
}

func TestStage4DurableRetainIncludesPausedDisabledUnboundExcludesRevokedDeletedRetired(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "stage4_durable_retain.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := sqlite.Migrate(db); err != nil {
		t.Fatal(err)
	}

	nowMS := int64(1_760_000_000_000)
	protector, _ := security.NewProtector([]byte("0123456789abcdef0123456789abcdef"))
	r := repo.New(db)
	keySvc := freshkeys.New(r, protector, freshkeys.WithClock(func() int64 { return nowMS }))
	policies := policystore.New(db)

	mkKey := func(name string) identity.APIKeyID {
		req, _ := identity.NewAPIKeyID()
		res, _, err := keySvc.CreateNamed(ctx, string(req), name)
		if err != nil {
			t.Fatal(err)
		}
		return res.Key.ID
	}
	kActive := mkKey("Active")
	kPaused := mkKey("Paused")
	kExpired := mkKey("Expired")
	kRevoked := mkKey("Revoked")

	if _, err := keySvc.Pause(ctx, string(kPaused)); err != nil {
		t.Fatal(err)
	}
	if _, err := keySvc.SetExpiry(ctx, string(kExpired), nowMS-1000); err != nil {
		t.Fatal(err)
	}
	revokeOp := repo.Operation{
		ID: "99999999999999999999999999999999", TargetID: string(kRevoked), KeeperID: string(kActive),
		Mode: "revoke", RunID: "r1", Generation: "g1", Revision: 1, Outcome: repo.OutcomePending,
		Steps: []repo.KeyStep{{Name: "revoke", State: "unattempted"}}, CreatedAtMS: nowMS,
	}
	if err := r.BeginOperation(ctx, revokeOp); err != nil {
		t.Fatal(err)
	}
	revokeOp.Steps[0].State = "observed"
	revokeOp.Steps[0].Returned = true
	revokeOp.Outcome = repo.OutcomeCommitted
	revokeOp.CompletedAtMS = nowMS
	if err := r.SaveOperation(ctx, revokeOp); err != nil {
		t.Fatal(err)
	}

	polActiveID, _ := resourcepolicy.NewPolicyID()
	rKeepID, _ := resourcepolicy.NewRuleID()
	rRetireID, _ := resourcepolicy.NewRuleID()
	if err := policies.CreatePolicy(ctx, resourcepolicy.QuotaPolicy{
		ID: polActiveID, Name: "active-pol", Revision: 1, State: resourcepolicy.StateActive,
		PolicySpec: resourcepolicy.PolicySpec{
			Enforcement: resourcepolicy.EnforcementObserved, Action: resourcepolicy.ActionNotify,
			Rules: []resourcepolicy.QuotaRule{
				{ID: rKeepID, Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementHard, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityCrashDurable, LimitValue: 100, Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowLifetime}},
				{ID: rRetireID, Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementHard, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityCrashDurable, LimitValue: 200, Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowLifetime}},
			},
		},
		CreatedAtMS: nowMS, UpdatedAtMS: nowMS,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := policies.UpsertBinding(ctx, kActive, polActiveID, true, nowMS); err != nil {
		t.Fatal(err)
	}
	// Retire rRetireID via UpdatePolicy.
	if _, err := policies.UpdatePolicy(ctx, polActiveID, 1, "active-pol", resourcepolicy.PolicySpec{
		Enforcement: resourcepolicy.EnforcementObserved, Action: resourcepolicy.ActionNotify,
		Rules: []resourcepolicy.QuotaRule{
			{ID: rKeepID, Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementHard, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityCrashDurable, LimitValue: 100, Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowLifetime}},
		},
	}, nowMS); err != nil {
		t.Fatal(err)
	}

	polDisabledID, _ := resourcepolicy.NewPolicyID()
	rDisabledID, _ := resourcepolicy.NewRuleID()
	if err := policies.CreatePolicy(ctx, resourcepolicy.QuotaPolicy{
		ID: polDisabledID, Name: "disabled-pol", Revision: 1, State: resourcepolicy.StateActive,
		PolicySpec: resourcepolicy.PolicySpec{
			Enforcement: resourcepolicy.EnforcementObserved, Action: resourcepolicy.ActionNotify,
			Rules: []resourcepolicy.QuotaRule{
				{ID: rDisabledID, Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementHard, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityCrashDurable, LimitValue: 100, Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowLifetime}},
			},
		},
		CreatedAtMS: nowMS, UpdatedAtMS: nowMS,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := policies.SetPolicyState(ctx, polDisabledID, 1, resourcepolicy.StateDisabled, nowMS); err != nil {
		t.Fatal(err)
	}

	polUnboundID, _ := resourcepolicy.NewPolicyID()
	rUnboundID, _ := resourcepolicy.NewRuleID()
	if err := policies.CreatePolicy(ctx, resourcepolicy.QuotaPolicy{
		ID: polUnboundID, Name: "unbound-pol", Revision: 1, State: resourcepolicy.StateActive,
		PolicySpec: resourcepolicy.PolicySpec{
			Enforcement: resourcepolicy.EnforcementObserved, Action: resourcepolicy.ActionNotify,
			Rules: []resourcepolicy.QuotaRule{
				{ID: rUnboundID, Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementHard, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityCrashDurable, LimitValue: 100, Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowLifetime}},
			},
		},
		CreatedAtMS: nowMS, UpdatedAtMS: nowMS,
	}); err != nil {
		t.Fatal(err)
	}

	polDeletedID, _ := resourcepolicy.NewPolicyID()
	rDeletedPolID, _ := resourcepolicy.NewRuleID()
	if err := policies.CreatePolicy(ctx, resourcepolicy.QuotaPolicy{
		ID: polDeletedID, Name: "deleted-pol", Revision: 1, State: resourcepolicy.StateActive,
		PolicySpec: resourcepolicy.PolicySpec{
			Enforcement: resourcepolicy.EnforcementObserved, Action: resourcepolicy.ActionNotify,
			Rules: []resourcepolicy.QuotaRule{
				{ID: rDeletedPolID, Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementHard, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityCrashDurable, LimitValue: 100, Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowLifetime}},
			},
		},
		CreatedAtMS: nowMS, UpdatedAtMS: nowMS,
	}); err != nil {
		t.Fatal(err)
	}
	if err := policies.DeletePolicy(ctx, polDeletedID, nowMS); err != nil {
		t.Fatal(err)
	}

	poolActiveID, _ := resourcepolicy.NewPoolID()
	prKeepID, _ := resourcepolicy.NewRuleID()
	prRetireID, _ := resourcepolicy.NewRuleID()
	if err := policies.CreatePool(ctx, resourcepolicy.SharedQuotaPool{
		ID: poolActiveID, Name: "active-pool", Revision: 1, State: resourcepolicy.StateActive,
		Rules: []resourcepolicy.QuotaRule{
			{ID: prKeepID, Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementHard, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityCrashDurable, LimitValue: 100, Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowLifetime}},
			{ID: prRetireID, Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementHard, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityCrashDurable, LimitValue: 200, Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowLifetime}},
		},
		CreatedAtMS: nowMS, UpdatedAtMS: nowMS,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := policies.UpdatePool(ctx, poolActiveID, 1, "active-pool", []resourcepolicy.QuotaRule{
		{ID: prKeepID, Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementHard, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityCrashDurable, LimitValue: 100, Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowLifetime}},
	}, nowMS); err != nil {
		t.Fatal(err)
	}

	poolDisabledID, _ := resourcepolicy.NewPoolID()
	prDisabledID, _ := resourcepolicy.NewRuleID()
	if err := policies.CreatePool(ctx, resourcepolicy.SharedQuotaPool{
		ID: poolDisabledID, Name: "disabled-pool", Revision: 1, State: resourcepolicy.StateActive,
		Rules: []resourcepolicy.QuotaRule{
			{ID: prDisabledID, Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementHard, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityCrashDurable, LimitValue: 100, Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowLifetime}},
		},
		CreatedAtMS: nowMS, UpdatedAtMS: nowMS,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := policies.SetPoolState(ctx, poolDisabledID, 1, resourcepolicy.StateDisabled, nowMS); err != nil {
		t.Fatal(err)
	}

	poolDeletedID, _ := resourcepolicy.NewPoolID()
	prDeletedID, _ := resourcepolicy.NewRuleID()
	if err := policies.CreatePool(ctx, resourcepolicy.SharedQuotaPool{
		ID: poolDeletedID, Name: "deleted-pool", Revision: 1, State: resourcepolicy.StateActive,
		Rules: []resourcepolicy.QuotaRule{
			{ID: prDeletedID, Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementHard, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityCrashDurable, LimitValue: 100, Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowLifetime}},
		},
		CreatedAtMS: nowMS, UpdatedAtMS: nowMS,
	}); err != nil {
		t.Fatal(err)
	}
	if err := policies.DeletePool(ctx, poolDeletedID, nowMS); err != nil {
		t.Fatal(err)
	}

	snap, err := keySvc.BuildPolicySnapshot(ctx, "inst-dr", "gen-dr")
	if err != nil {
		t.Fatal(err)
	}
	assertStrictSnapshotJSON(t, snap)
	if snap.DurableRetain == nil {
		t.Fatalf("expected non-nil DurableRetain")
	}
	if !slices.Contains(snap.DurableRetain.LiveKeyIDs, string(kActive)) ||
		!slices.Contains(snap.DurableRetain.LiveKeyIDs, string(kPaused)) ||
		!slices.Contains(snap.DurableRetain.LiveKeyIDs, string(kExpired)) ||
		slices.Contains(snap.DurableRetain.LiveKeyIDs, string(kRevoked)) {
		t.Fatalf("LiveKeyIDs unexpected: %v", snap.DurableRetain.LiveKeyIDs)
	}
	wantPolicyRules := []string{
		string(polActiveID) + ":" + string(rKeepID),
		string(polDisabledID) + ":" + string(rDisabledID),
		string(polUnboundID) + ":" + string(rUnboundID),
	}
	slices.Sort(wantPolicyRules)
	if !slices.Equal(snap.DurableRetain.LivePolicyRuleKeys, wantPolicyRules) {
		t.Fatalf("LivePolicyRuleKeys = %v, want %v", snap.DurableRetain.LivePolicyRuleKeys, wantPolicyRules)
	}
	wantPoolRules := []string{
		string(poolActiveID) + ":" + string(prKeepID),
		string(poolDisabledID) + ":" + string(prDisabledID),
	}
	slices.Sort(wantPoolRules)
	if !slices.Equal(snap.DurableRetain.LivePoolRuleKeys, wantPoolRules) {
		t.Fatalf("LivePoolRuleKeys = %v, want %v", snap.DurableRetain.LivePoolRuleKeys, wantPoolRules)
	}

	// When all remaining keys/policies/pools are deleted/revoked, DurableRetain stays non-nil with empty slices!
	if _, err := db.Exec(`update gateway_api_key_identities set lifecycle = 'superseded', updated_at_ms = ?`, nowMS+1); err != nil {
		t.Fatal(err)
	}
	for _, pid := range []resourcepolicy.PolicyID{polActiveID, polDisabledID, polUnboundID} {
		if _, err := db.Exec(`delete from gateway_api_key_policy_bindings where policy_id = ?`, string(pid)); err != nil {
			t.Fatal(err)
		}
		if err := policies.DeletePolicy(ctx, pid, nowMS+1); err != nil {
			t.Fatal(err)
		}
	}
	for _, pid := range []resourcepolicy.PoolID{poolActiveID, poolDisabledID} {
		if err := policies.DeletePool(ctx, pid, nowMS+1); err != nil {
			t.Fatal(err)
		}
	}
	snapEmpty, err := keySvc.BuildPolicySnapshot(ctx, "inst-dr", "gen-dr")
	if err != nil {
		t.Fatal(err)
	}
	if snapEmpty.DurableRetain == nil || len(snapEmpty.DurableRetain.LiveKeyIDs) != 0 ||
		len(snapEmpty.DurableRetain.LivePolicyRuleKeys) != 0 || len(snapEmpty.DurableRetain.LivePoolRuleKeys) != 0 {
		t.Fatalf("empty DurableRetain = %+v, want non-nil with empty slices", snapEmpty.DurableRetain)
	}
}

func TestStage4PublicationVersionPersistsMonotonicFloorAcrossRestartsAndBackwardClock(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "stage4_pubver_restart.sqlite"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer db.Close()
	if err := sqlite.Migrate(db); err != nil {
		t.Fatalf("sqlite.Migrate: %v", err)
	}

	protector, err := security.NewProtector([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("NewProtector: %v", err)
	}

	nowMS1 := int64(1_760_000_000_000)
	svc1 := freshkeys.New(
		repo.New(db),
		protector,
		freshkeys.WithClock(func() int64 { return nowMS1 }),
		freshkeys.WithFreshnessProbe(func(context.Context) freshkeys.UsageFreshnessSnapshot {
			return freshkeys.UsageFreshnessSnapshot{
				Present:              true,
				Phase:                "running",
				LastSuccessfulPollAt: nowMS1,
				MaxFreshnessLagMS:    60_000,
			}
		}),
	)

	var lastPub1 int64
	var floorAfterFirst string
	var floorUpdatedAtAfterFirst int64
	for i := range 10 {
		snap, err := svc1.BuildPolicySnapshot(ctx, "inst-pub-restart", "gen-pub-1")
		if err != nil {
			t.Fatalf("svc1 BuildPolicySnapshot #%d: %v", i+1, err)
		}
		if snap.Revision != 1 {
			t.Fatalf("snap #%d Revision = %d, want 1", i+1, snap.Revision)
		}
		if snap.PublicationVersion <= lastPub1 {
			t.Fatalf("svc1 snap #%d PublicationVersion = %d <= prev %d", i+1, snap.PublicationVersion, lastPub1)
		}
		lastPub1 = snap.PublicationVersion

		var floorVal string
		var floorUpdatedAt int64
		if err := db.QueryRow(`select value, updated_at_ms from settings where key = ?`, sqlite.GatewayPolicyPublicationVersionFloorKey).
			Scan(&floorVal, &floorUpdatedAt); err != nil {
			t.Fatalf("query %s after snap #%d: %v", sqlite.GatewayPolicyPublicationVersionFloorKey, i+1, err)
		}
		if i == 0 {
			floorAfterFirst = floorVal
			floorUpdatedAtAfterFirst = floorUpdatedAt
		} else if floorVal != floorAfterFirst || floorUpdatedAt != floorUpdatedAtAfterFirst {
			t.Fatalf("unexpected SQLite floor rewrite on normal refresh #%d: got (%s, %d), want (%s, %d)",
				i+1, floorVal, floorUpdatedAt, floorAfterFirst, floorUpdatedAtAfterFirst)
		}
		nowMS1 += 1_000
	}

	// Restart with a brand-new Service against the SAME SQLite DB AND wall clock moved sharply backward.
	nowMS2 := int64(1_500_000_000_000)
	svc2 := freshkeys.New(
		repo.New(db),
		protector,
		freshkeys.WithClock(func() int64 { return nowMS2 }),
		freshkeys.WithFreshnessProbe(func(context.Context) freshkeys.UsageFreshnessSnapshot {
			return freshkeys.UsageFreshnessSnapshot{
				Present:              true,
				Phase:                "running",
				LastSuccessfulPollAt: nowMS2,
				MaxFreshnessLagMS:    60_000,
			}
		}),
	)
	snap2, err := svc2.BuildPolicySnapshot(ctx, "inst-pub-restart", "gen-pub-2")
	if err != nil {
		t.Fatalf("svc2 BuildPolicySnapshot: %v", err)
	}
	if snap2.PublicationVersion <= lastPub1 {
		t.Fatalf("post-restart PublicationVersion = %d <= pre-restart lastPub1 = %d", snap2.PublicationVersion, lastPub1)
	}
	snap2b, err := svc2.BuildPolicySnapshot(ctx, "inst-pub-restart", "gen-pub-2")
	if err != nil {
		t.Fatalf("svc2 second BuildPolicySnapshot: %v", err)
	}
	if snap2b.PublicationVersion <= snap2.PublicationVersion {
		t.Fatalf("svc2 second PublicationVersion = %d <= first = %d", snap2b.PublicationVersion, snap2.PublicationVersion)
	}
}
