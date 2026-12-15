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
	var freshnessSnap freshkeys.UsageFreshnessSnapshot

	protector, err := security.NewProtector([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("NewProtector: %v", err)
	}
	keySvc := freshkeys.New(
		repo.New(db),
		protector,
		freshkeys.WithClock(func() int64 { return nowMS }),
		freshkeys.WithFreshnessProbe(func(context.Context) freshkeys.UsageFreshnessSnapshot {
			return freshnessSnap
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
	if snap0.SchemaVersion != 3 {
		t.Fatalf("SchemaVersion = %d, want 3", snap0.SchemaVersion)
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
			return freshkeys.UsageFreshnessSnapshot{Present: true, Phase: "running", MaxFreshnessLagMS: 60_000}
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
