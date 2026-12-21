package governance_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/application/quotaevaluation"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	keyrepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/freshkeys"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/security"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/freshkeys"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/governance"
)

func seedGovernanceUsageEvent(t *testing.T, db *sql.DB, evID int64, keyID identity.APIKeyID, tsMS int64, model string, tokens int64) {
	t.Helper()
	h := sha256.Sum256([]byte(fmt.Sprintf("gov-hardening-ev-%d-%s-%d", evID, keyID, tsMS)))
	evHash := hex.EncodeToString(h[:])
	if _, err := db.Exec(`insert into usage_events (id, event_hash, timestamp_ms, timestamp, model, requested_model, total_tokens, failed, created_at_ms)
		values (?, ?, ?, '2026-01-01T00:00:00Z', ?, ?, ?, 0, ?)`, evID, evHash, tsMS, model, model, tokens, tsMS); err != nil {
		t.Fatalf("insert usage_events: %v", err)
	}
	if _, err := db.Exec(`insert into gateway_usage_identity_projection_v1
		(usage_event_id, event_hash, evidence_timestamp_ms, api_key_state, api_key_id, credential_state, schema_version, projected_at_ms)
		values (?, ?, ?, 'mapped', ?, 'unknown', 1, ?)`, evID, evHash, tsMS, string(keyID), tsMS+1); err != nil {
		t.Fatalf("insert projection: %v", err)
	}
	if _, err := db.Exec(`update gateway_usage_identity_projection_state set status='ready', last_processed_event_id = max(last_processed_event_id, ?) where state_name='canonical_identity_v1'`, evID); err != nil {
		t.Fatalf("update projection state: %v", err)
	}
}

func seedGovernanceStaleOrAmbiguousEvent(t *testing.T, db *sql.DB, evID int64, state, sourceHash string, tsMS int64, model string, tokens int64) {
	t.Helper()
	h := sha256.Sum256([]byte(fmt.Sprintf("gov-hardening-stale-%d-%s-%d", evID, sourceHash, tsMS)))
	evHash := hex.EncodeToString(h[:])
	if _, err := db.Exec(`insert into usage_events (id, event_hash, timestamp_ms, timestamp, model, requested_model, total_tokens, failed, created_at_ms)
		values (?, ?, ?, '2026-01-01T00:00:00Z', ?, ?, ?, 0, ?)`, evID, evHash, tsMS, model, model, tokens, tsMS); err != nil {
		t.Fatalf("insert stale usage_events: %v", err)
	}
	if _, err := db.Exec(`insert into gateway_usage_identity_projection_v1
		(usage_event_id, event_hash, evidence_timestamp_ms, api_key_state, api_key_id, api_key_source_hash, credential_state, schema_version, projected_at_ms)
		values (?, ?, ?, ?, null, ?, 'unknown', 1, ?)`, evID, evHash, tsMS, state, sourceHash, tsMS+1); err != nil {
		t.Fatalf("insert stale projection: %v", err)
	}
	if _, err := db.Exec(`update gateway_usage_identity_projection_state set status='ready', last_processed_event_id = max(last_processed_event_id, ?) where state_name='canonical_identity_v1'`, evID); err != nil {
		t.Fatalf("update projection state: %v", err)
	}
}

func TestSharedPoolRetainsDepartedAndRevokedMemberUsageAcrossWindow(t *testing.T) {
	ctx := context.Background()
	db, _, _, nowMS := openGovernanceTestEnv(t)
	*nowMS = 1_760_000_000_000

	protector, err := security.NewProtector([]byte("governance-service-test-key-32!!"))
	if err != nil {
		t.Fatal(err)
	}
	probe := func(context.Context) quotaevaluation.UsageFreshnessSnapshot {
		return quotaevaluation.UsageFreshnessSnapshot{
			Present:              true,
			Phase:                "running",
			LastSuccessfulPollAt: *nowMS,
			MaxFreshnessLagMS:    60_000,
		}
	}
	fkProbe := func(context.Context) freshkeys.UsageFreshnessSnapshot {
		return freshkeys.UsageFreshnessSnapshot{
			Present:              true,
			Phase:                "running",
			LastSuccessfulPollAt: *nowMS,
			MaxFreshnessLagMS:    60_000,
		}
	}
	repo := keyrepo.New(db)
	keys := freshkeys.New(repo, protector, freshkeys.WithClock(func() int64 { return *nowMS }), freshkeys.WithFreshnessProbe(fkProbe))
	svc := governance.New(db, governance.WithClock(func() int64 { return *nowMS }), governance.WithFreshnessProbe(probe))

	collectionStart := *nowMS - 100_000
	if _, err := db.Exec(`insert into settings (key, value, updated_at_ms) values ('fresh_usage_collection_started_at_ms', ?, 1)`, collectionStart); err != nil {
		t.Fatal(err)
	}

	reqA, _ := identity.NewAPIKeyID()
	kA, _, err := keys.CreateNamed(ctx, string(reqA), "Member A")
	if err != nil {
		t.Fatal(err)
	}
	reqB, _ := identity.NewAPIKeyID()
	kB, _, err := keys.CreateNamed(ctx, string(reqB), "Member B")
	if err != nil {
		t.Fatal(err)
	}
	reqC, _ := identity.NewAPIKeyID()
	kC, _, err := keys.CreateNamed(ctx, string(reqC), "Member C")
	if err != nil {
		t.Fatal(err)
	}

	durRolling := int64(20_000)
	durFirstUse := int64(30_000)
	pool, err := svc.CreatePool(ctx, governance.CreatePoolRequest{
		Name: "Historical Pool",
		Rules: []governance.QuotaRuleInput{
			{
				Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementSoft,
				Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone,
				LimitValue: 2,
				Window:     governance.WindowInput{Kind: resourcepolicy.WindowRolling, DurationMS: &durRolling},
			},
			{
				Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementSoft,
				Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone,
				LimitValue: 2,
				Window:     governance.WindowInput{Kind: resourcepolicy.WindowFirstUse, DurationMS: &durFirstUse},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. kA and kB join at t0; kA spends 2 requests (including a same-ms spend and leave) then leaves.
	tJoin := *nowMS
	if _, err := svc.AddPoolMember(ctx, string(pool.ID), string(kA.Key.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddPoolMember(ctx, string(pool.ID), string(kB.Key.ID)); err != nil {
		t.Fatal(err)
	}
	// Same-millisecond join-spend-leave: event 1 at tJoin, event 2 at tJoin+1000, leave at tJoin+1000.
	seedGovernanceUsageEvent(t, db, 1, kA.Key.ID, tJoin, "gpt-4o", 100)
	*nowMS = tJoin + 1000
	seedGovernanceUsageEvent(t, db, 2, kA.Key.ID, *nowMS, "gpt-4o", 100)
	if err := svc.RemovePoolMember(ctx, string(pool.ID), string(kA.Key.ID)); err != nil {
		t.Fatal(err)
	}
	// Event 3 after kA left must NOT be attributed to the pool while kA is outside the pool.
	*nowMS = tJoin + 3000
	seedGovernanceUsageEvent(t, db, 3, kA.Key.ID, *nowMS, "gpt-4o", 100)

	// Remaining member kB MUST still be blocked for both rolling and first_use rules!
	eff, err := svc.GetKeyEffectivePolicy(ctx, kB.Key.ID, *nowMS)
	if err != nil {
		t.Fatal(err)
	}
	if len(eff.SharedPools) != 1 || len(eff.SharedPools[0].SoftHolds) != 2 {
		t.Fatalf("after kA left, expected both pool rules blocked for kB: %+v", eff.SharedPools)
	}
	rollingRule := eff.SharedPools[0].QuotaRules[0]
	firstUseRule := eff.SharedPools[0].QuotaRules[1]
	if rollingRule.Used == nil || *rollingRule.Used != 2 {
		t.Fatalf("rolling used = %v, want 2 (excluding post-leave event 3)", rollingRule.Used)
	}
	if rollingRule.NextResetAtMS == nil || *rollingRule.NextResetAtMS != tJoin+durRolling {
		t.Fatalf("rolling recovery = %v, want %d", rollingRule.NextResetAtMS, tJoin+durRolling)
	}
	if firstUseRule.Used == nil || *firstUseRule.Used != 2 || firstUseRule.FirstUseAnchorMS != tJoin {
		t.Fatalf("first_use rule = %+v, want used=2 anchor=%d", firstUseRule, tJoin)
	}

	snap, err := keys.BuildPolicySnapshot(ctx, "inst-hist", "gen-hist")
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Pools) != 1 || len(snap.Pools[0].SoftQuota) != 2 {
		t.Fatalf("snapshot pools after kA left = %+v, want 2 blocked soft holds", snap.Pools)
	}
	if snap.Pools[0].SoftQuota[0].Used != 2 || snap.Pools[0].SoftQuota[0].ResumesAtMS != tJoin+durRolling {
		t.Fatalf("snapshot rolling hold = %+v, want used=2 resumesAt=%d", snap.Pools[0].SoftQuota[0], tJoin+durRolling)
	}

	// 2. Rejoin kA -> must NOT double-count events 1 & 2, and now sees all 3 events of kA.
	*nowMS = tJoin + 4000
	if _, err := svc.AddPoolMember(ctx, string(pool.ID), string(kA.Key.ID)); err != nil {
		t.Fatal(err)
	}
	effRejoin, err := svc.GetKeyEffectivePolicy(ctx, kB.Key.ID, *nowMS)
	if err != nil {
		t.Fatal(err)
	}
	if effRejoin.SharedPools[0].QuotaRules[0].Used == nil || *effRejoin.SharedPools[0].QuotaRules[0].Used != 3 {
		t.Fatalf("after kA rejoin used = %v, want 3 (deduplicated)", effRejoin.SharedPools[0].QuotaRules[0].Used)
	}
	if err := svc.RemovePoolMember(ctx, string(pool.ID), string(kA.Key.ID)); err != nil {
		t.Fatal(err)
	}

	// 3. Member C joins a fresh pool, spends to limit, and is formally revoked via commitOperationIdentityTx -> remaining member still blocked!
	poolRev, err := svc.CreatePool(ctx, governance.CreatePoolRequest{
		Name: "Revoked History Pool",
		Rules: []governance.QuotaRuleInput{{
			Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementSoft,
			Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone,
			LimitValue: 1,
			Window:     governance.WindowInput{Kind: resourcepolicy.WindowRolling, DurationMS: &durRolling},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	*nowMS = tJoin + 5000
	if _, err := svc.AddPoolMember(ctx, string(poolRev.ID), string(kC.Key.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddPoolMember(ctx, string(poolRev.ID), string(kB.Key.ID)); err != nil {
		t.Fatal(err)
	}
	seedGovernanceUsageEvent(t, db, 4, kC.Key.ID, *nowMS, "gpt-4o", 50)
	*nowMS = tJoin + 6000
	opID, _ := identity.NewAPIKeyID()
	if err := repo.BeginOperation(ctx, keyrepo.Operation{
		ID:            string(opID),
		Revision:      1,
		Mode:          "revoke",
		TargetID:      string(kC.Key.ID),
		RunID:         "run-batch2",
		Generation:    "gen-batch2",
		Outcome:       keyrepo.OutcomeCommitted,
		Steps:         []keyrepo.KeyStep{{Name: "revoke", State: "observed"}},
		CreatedAtMS:   *nowMS,
		CompletedAtMS: *nowMS,
	}); err != nil {
		t.Fatalf("BeginOperation revoke kC: %v", err)
	}

	// kC is removed from active memberships, but its in-pool usage still blocks kB.
	effRev, err := svc.GetKeyEffectivePolicy(ctx, kB.Key.ID, *nowMS)
	if err != nil {
		t.Fatal(err)
	}
	var foundRevPool *governance.EffectivePoolView
	for i := range effRev.SharedPools {
		if effRev.SharedPools[i].PoolID == poolRev.ID {
			foundRevPool = &effRev.SharedPools[i]
			break
		}
	}
	if foundRevPool == nil || len(foundRevPool.SoftHolds) != 1 || foundRevPool.SoftHolds[0].State != "blocked" || foundRevPool.SoftHolds[0].Used != 1 {
		t.Fatalf("revoked member pool view = %+v, want blocked used=1", foundRevPool)
	}
	snapRev, err := keys.BuildPolicySnapshot(ctx, "inst-hist", "gen-hist")
	if err != nil {
		t.Fatal(err)
	}
	var foundSnapRev *freshkeys.PolicySnapshotPool
	for i := range snapRev.Pools {
		if snapRev.Pools[i].PoolID == string(poolRev.ID) {
			foundSnapRev = &snapRev.Pools[i]
			break
		}
	}
	if foundSnapRev == nil || len(foundSnapRev.SoftQuota) != 1 || foundSnapRev.SoftQuota[0].State != "blocked" || foundSnapRev.SoftQuota[0].Used != 1 {
		t.Fatalf("revoked member snapshot pool = %+v, want blocked used=1", foundSnapRev)
	}

	// 4. Pre-collection historical member cannot clear coverage_blocked by leaving.
	poolPreCol, err := svc.CreatePool(ctx, governance.CreatePoolRequest{
		Name: "PreCollection History Pool",
		Rules: []governance.QuotaRuleInput{{
			Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementSoft,
			Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone,
			LimitValue: 5,
			Window:     governance.WindowInput{Kind: resourcepolicy.WindowLifetime},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	reqOld, _ := identity.NewAPIKeyID()
	kOld, _, err := keys.CreateNamed(ctx, string(reqOld), "PreCollection Member")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddPoolMember(ctx, string(poolPreCol.ID), string(kOld.Key.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddPoolMember(ctx, string(poolPreCol.ID), string(kB.Key.ID)); err != nil {
		t.Fatal(err)
	}
	// Backdate kOld's identity creation and membership join before collectionStart and then remove kOld.
	if _, err := db.Exec(`update gateway_api_key_identities set created_at_ms = ? where id = ?`,
		collectionStart-10_000, string(kOld.Key.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`update gateway_shared_quota_pool_membership_history set joined_at_ms = ? where pool_id = ? and api_key_id = ?`,
		collectionStart-5_000, string(poolPreCol.ID), string(kOld.Key.ID)); err != nil {
		t.Fatal(err)
	}
	if err := svc.RemovePoolMember(ctx, string(poolPreCol.ID), string(kOld.Key.ID)); err != nil {
		t.Fatal(err)
	}
	effPreCol, err := svc.GetKeyEffectivePolicy(ctx, kB.Key.ID, *nowMS)
	if err != nil {
		t.Fatal(err)
	}
	var foundPreCol *governance.EffectivePoolView
	for i := range effPreCol.SharedPools {
		if effPreCol.SharedPools[i].PoolID == poolPreCol.ID {
			foundPreCol = &effPreCol.SharedPools[i]
			break
		}
	}
	if foundPreCol == nil || len(foundPreCol.SoftHolds) != 1 || foundPreCol.SoftHolds[0].State != "coverage_blocked" || foundPreCol.SoftHolds[0].Reason != "collection_started_after_window" {
		t.Fatalf("pre-collection departed member pool = %+v, want coverage_blocked(collection_started_after_window)", foundPreCol)
	}
}

func TestCollectionStartedZeroFailsClosedAndRefusesAnchorPersistence(t *testing.T) {
	ctx := context.Background()
	db, _, _, nowMS := openGovernanceTestEnv(t)
	*nowMS = 1_760_000_000_000

	protector, err := security.NewProtector([]byte("governance-service-test-key-32!!"))
	if err != nil {
		t.Fatal(err)
	}
	probe := func(context.Context) quotaevaluation.UsageFreshnessSnapshot {
		return quotaevaluation.UsageFreshnessSnapshot{
			Present:              true,
			Phase:                "running",
			LastSuccessfulPollAt: *nowMS,
			MaxFreshnessLagMS:    60_000,
		}
	}
	fkProbe := func(context.Context) freshkeys.UsageFreshnessSnapshot {
		return freshkeys.UsageFreshnessSnapshot{
			Present:              true,
			Phase:                "running",
			LastSuccessfulPollAt: *nowMS,
			MaxFreshnessLagMS:    60_000,
		}
	}
	keys := freshkeys.New(keyrepo.New(db), protector, freshkeys.WithClock(func() int64 { return *nowMS }), freshkeys.WithFreshnessProbe(fkProbe))
	svc := governance.New(db, governance.WithClock(func() int64 { return *nowMS }), governance.WithFreshnessProbe(probe))

	reqID, _ := identity.NewAPIKeyID()
	k, _, err := keys.CreateNamed(ctx, string(reqID), "Zero Collection Start Key")
	if err != nil {
		t.Fatal(err)
	}

	dur := int64(3_600_000)
	pol, err := svc.CreatePolicy(ctx, governance.CreatePolicyRequest{
		Name: "Zero Collection Start Policy",
		Rules: []governance.QuotaRuleInput{
			{
				Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementSoft,
				Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone,
				LimitValue: 5,
				Window:     governance.WindowInput{Kind: resourcepolicy.WindowRolling, DurationMS: &dur},
			},
			{
				Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementSoft,
				Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone,
				LimitValue: 5,
				Window:     governance.WindowInput{Kind: resourcepolicy.WindowFirstUse, DurationMS: &dur},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.BindKeyPolicy(ctx, string(k.Key.ID), governance.BindKeyPolicyRequest{PolicyID: pol.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`update gateway_usage_identity_projection_state set status='ready', last_processed_event_id=0 where state_name='canonical_identity_v1'`); err != nil {
		t.Fatal(err)
	}

	for _, settingCase := range []struct {
		name string
		sql  string
	}{
		{"unset", `delete from settings where key = 'fresh_usage_collection_started_at_ms'`},
		{"zero", `insert into settings (key, value, updated_at_ms) values ('fresh_usage_collection_started_at_ms', '0', 1) on conflict(key) do update set value='0'`},
		{"invalid", `insert into settings (key, value, updated_at_ms) values ('fresh_usage_collection_started_at_ms', 'not-a-number', 1) on conflict(key) do update set value='not-a-number'`},
	} {
		t.Run(settingCase.name, func(t *testing.T) {
			if _, err := db.Exec(settingCase.sql); err != nil {
				t.Fatal(err)
			}
			eff, err := svc.GetKeyEffectivePolicy(ctx, k.Key.ID, *nowMS)
			if err != nil {
				t.Fatal(err)
			}
			if len(eff.SoftHolds) != 2 {
				t.Fatalf("effective SoftHolds = %+v, want 2 coverage_blocked holds", eff.SoftHolds)
			}
			for _, h := range eff.SoftHolds {
				if h.State != "coverage_blocked" || h.Reason != "collection_started_after_window" {
					t.Fatalf("effective hold = %+v, want coverage_blocked(collection_started_after_window)", h)
				}
			}

			snap, err := keys.BuildPolicySnapshot(ctx, "inst-z", "gen-z")
			if err != nil {
				t.Fatal(err)
			}
			if len(snap.Keys) != 1 || snap.Keys[0].SoftQuota == nil || len(snap.Keys[0].SoftQuota.Holds) != 2 {
				t.Fatalf("snapshot SoftQuota = %+v, want 2 coverage_blocked holds", snap.Keys)
			}
			for _, h := range snap.Keys[0].SoftQuota.Holds {
				if h.State != "coverage_blocked" || h.Reason != "collection_started_after_window" {
					t.Fatalf("snapshot hold = %+v, want coverage_blocked(collection_started_after_window)", h)
				}
			}
		})
	}

	// Seed a usage event while collection start is still unset/invalid -> first_use anchor MUST NOT be persisted.
	seedGovernanceUsageEvent(t, db, 1, k.Key.ID, *nowMS-1000, "gpt-4o", 100)
	if _, err := keys.BuildPolicySnapshot(ctx, "inst-z", "gen-z"); err != nil {
		t.Fatal(err)
	}
	var anchorCount int
	if err := db.QueryRow(`select count(*) from gateway_quota_first_use_anchors where subject_id = ?`, string(k.Key.ID)).Scan(&anchorCount); err != nil {
		t.Fatal(err)
	}
	if anchorCount != 0 {
		t.Fatalf("persisted %d first_use anchors with unset/invalid collection start, want 0", anchorCount)
	}
}

func TestRotatedInFlightStaleEventsCountedAndAmbiguousFailsClosed(t *testing.T) {
	ctx := context.Background()
	db, _, _, nowMS := openGovernanceTestEnv(t)
	*nowMS = 1_760_000_000_000

	protector, err := security.NewProtector([]byte("governance-service-test-key-32!!"))
	if err != nil {
		t.Fatal(err)
	}
	probe := func(context.Context) quotaevaluation.UsageFreshnessSnapshot {
		return quotaevaluation.UsageFreshnessSnapshot{
			Present:              true,
			Phase:                "running",
			LastSuccessfulPollAt: *nowMS,
			MaxFreshnessLagMS:    60_000,
		}
	}
	fkProbe := func(context.Context) freshkeys.UsageFreshnessSnapshot {
		return freshkeys.UsageFreshnessSnapshot{
			Present:              true,
			Phase:                "running",
			LastSuccessfulPollAt: *nowMS,
			MaxFreshnessLagMS:    60_000,
		}
	}
	repo := keyrepo.New(db)
	keys := freshkeys.New(repo, protector, freshkeys.WithClock(func() int64 { return *nowMS }), freshkeys.WithFreshnessProbe(fkProbe))
	svc := governance.New(db, governance.WithClock(func() int64 { return *nowMS }), governance.WithFreshnessProbe(probe))

	if _, err := db.Exec(`insert into settings (key, value, updated_at_ms) values ('fresh_usage_collection_started_at_ms', ?, 1)`, *nowMS-100_000); err != nil {
		t.Fatal(err)
	}

	reqID, _ := identity.NewAPIKeyID()
	created, _, err := keys.CreateNamed(ctx, string(reqID), "Rotate Target Key")
	if err != nil {
		t.Fatal(err)
	}
	kID := created.Key.ID
	recBefore, err := repo.ByID(ctx, kID)
	if err != nil || recBefore == nil {
		t.Fatalf("ByID before rotate: %v", err)
	}
	oldHash := recBefore.Hash

	// Simulate committed in-place rotation retiring oldHash at tRotate.
	tRotate := *nowMS - 5000
	newSecret := model.WorkspaceClientKeyPrefix + strings.Repeat("e", 64)
	newHashSum := sha256.Sum256([]byte(newSecret))
	newHash := hex.EncodeToString(newHashSum[:])
	newCipher, err := protector.ProtectString(newSecret)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`insert into fresh_client_api_key_secret_history
		(secret_hash, api_key_id, secret_ciphertext, masked_preview, origin, retired_at_ms, retired_by_request_id, next_secret_hash)
		values (?, ?, ?, ?, 'workspace', ?, '0123456789abcdef0123456789abcdef', ?)`,
		oldHash, string(kID), recBefore.Ciphertext, recBefore.Preview, tRotate, newHash); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`update fresh_client_api_keys set secret_hash = ?, secret_ciphertext = ?, masked_preview = ? where api_key_id = ?`,
		newHash, newCipher, model.MaskedClientKey(newSecret), string(kID)); err != nil {
		t.Fatal(err)
	}

	// Bind Soft rolling + first_use policy with limit 2 requests.
	dur := int64(20_000)
	pol, err := svc.CreatePolicy(ctx, governance.CreatePolicyRequest{
		Name: "Rotate Stale Accounting Policy",
		Rules: []governance.QuotaRuleInput{
			{
				Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementSoft,
				Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone,
				LimitValue: 2,
				Window:     governance.WindowInput{Kind: resourcepolicy.WindowRolling, DurationMS: &dur},
			},
			{
				Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementSoft,
				Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone,
				LimitValue: 2,
				Window:     governance.WindowInput{Kind: resourcepolicy.WindowFirstUse, DurationMS: &dur},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.BindKeyPolicy(ctx, string(kID), governance.BindKeyPolicyRequest{PolicyID: pol.ID}); err != nil {
		t.Fatal(err)
	}

	// Seed 2 post-rotation in-flight 'stale' events using oldHash at tRotate+500 and tRotate+1000.
	seedGovernanceStaleOrAmbiguousEvent(t, db, 1, "stale", oldHash, tRotate+500, "gpt-4o", 200)
	seedGovernanceStaleOrAmbiguousEvent(t, db, 2, "stale", oldHash, tRotate+1000, "gpt-4o", 300)

	eff, err := svc.GetKeyEffectivePolicy(ctx, kID, *nowMS)
	if err != nil {
		t.Fatal(err)
	}
	if len(eff.SoftHolds) != 2 {
		t.Fatalf("effective SoftHolds = %+v, want 2 blocked holds from in-flight stale events", eff.SoftHolds)
	}
	if eff.SoftHolds[0].State != "blocked" || eff.SoftHolds[0].Used != 2 || eff.SoftHolds[0].ResumesAtMS != tRotate+500+dur {
		t.Fatalf("rolling hold = %+v, want blocked used=2 resumesAt=%d", eff.SoftHolds[0], tRotate+500+dur)
	}
	if eff.SoftHolds[1].State != "blocked" || eff.SoftHolds[1].Used != 2 || eff.QuotaRules[1].FirstUseAnchorMS != tRotate+500 {
		t.Fatalf("first_use hold = %+v rule = %+v, want blocked used=2 anchor=%d", eff.SoftHolds[1], eff.QuotaRules[1], tRotate+500)
	}

	snap, err := keys.BuildPolicySnapshot(ctx, "inst-rot", "gen-rot")
	if err != nil {
		t.Fatal(err)
	}
	var activeSnapKey *freshkeys.PolicySnapshotKey
	for i := range snap.Keys {
		if snap.Keys[i].KeyID == string(kID) && snap.Keys[i].Lifecycle == "active" {
			activeSnapKey = &snap.Keys[i]
			break
		}
	}
	if activeSnapKey == nil || activeSnapKey.SoftQuota == nil || len(activeSnapKey.SoftQuota.Holds) != 2 {
		t.Fatalf("snapshot SoftQuota = %+v, want 2 blocked holds on active key", snap.Keys)
	}
	if activeSnapKey.SoftQuota.Holds[0].State != "blocked" || activeSnapKey.SoftQuota.Holds[0].Used != 2 || activeSnapKey.SoftQuota.Holds[0].ResumesAtMS != tRotate+500+dur {
		t.Fatalf("snapshot rolling hold = %+v, want blocked used=2 resumesAt=%d", activeSnapKey.SoftQuota.Holds[0], tRotate+500+dur)
	}
	// Now create a second key with an 'ambiguous' event on its hash -> MUST fail closed with identity_evidence_incomplete!
	reqAmb, _ := identity.NewAPIKeyID()
	kAmb, _, err := keys.CreateNamed(ctx, string(reqAmb), "Ambiguous Key")
	if err != nil {
		t.Fatal(err)
	}
	ambRec, err := repo.ByID(ctx, kAmb.Key.ID)
	if err != nil || ambRec == nil {
		t.Fatal(err)
	}
	if _, err := svc.BindKeyPolicy(ctx, string(kAmb.Key.ID), governance.BindKeyPolicyRequest{PolicyID: pol.ID}); err != nil {
		t.Fatal(err)
	}
	seedGovernanceStaleOrAmbiguousEvent(t, db, 3, "ambiguous", ambRec.Hash, *nowMS-1000, "gpt-4o", 100)

	effAmb, err := svc.GetKeyEffectivePolicy(ctx, kAmb.Key.ID, *nowMS)
	if err != nil {
		t.Fatal(err)
	}
	if len(effAmb.SoftHolds) != 2 {
		t.Fatalf("ambiguous effective SoftHolds = %+v, want 2 coverage_blocked holds", effAmb.SoftHolds)
	}
	for _, h := range effAmb.SoftHolds {
		if h.State != "coverage_blocked" || h.Reason != "identity_evidence_incomplete" {
			t.Fatalf("ambiguous hold = %+v, want coverage_blocked(identity_evidence_incomplete)", h)
		}
	}
	snapAmb, err := keys.BuildPolicySnapshot(ctx, "inst-rot", "gen-rot")
	if err != nil {
		t.Fatal(err)
	}
	var ambSnapKey *freshkeys.PolicySnapshotKey
	for i := range snapAmb.Keys {
		if snapAmb.Keys[i].KeyID == string(kAmb.Key.ID) {
			ambSnapKey = &snapAmb.Keys[i]
			break
		}
	}
	if ambSnapKey == nil || ambSnapKey.SoftQuota == nil || len(ambSnapKey.SoftQuota.Holds) != 2 {
		t.Fatalf("ambiguous snapshot key = %+v, want 2 coverage_blocked holds", ambSnapKey)
	}
	for _, h := range ambSnapKey.SoftQuota.Holds {
		if h.State != "coverage_blocked" || h.Reason != "identity_evidence_incomplete" {
			t.Fatalf("ambiguous snapshot hold = %+v, want coverage_blocked(identity_evidence_incomplete)", h)
		}
	}
}

func TestRevokedPoolMemberPreservesMappedUpToRetiredAtAndPostRevocationStale(t *testing.T) {
	ctx := context.Background()
	db, _, _, nowMS := openGovernanceTestEnv(t)
	*nowMS = 1_760_000_000_000

	protector, err := security.NewProtector([]byte("governance-service-test-key-32!!"))
	if err != nil {
		t.Fatal(err)
	}
	probe := func(context.Context) quotaevaluation.UsageFreshnessSnapshot {
		return quotaevaluation.UsageFreshnessSnapshot{
			Present:              true,
			Phase:                "running",
			LastSuccessfulPollAt: *nowMS,
			MaxFreshnessLagMS:    60_000,
		}
	}
	fkProbe := func(context.Context) freshkeys.UsageFreshnessSnapshot {
		return freshkeys.UsageFreshnessSnapshot{
			Present:              true,
			Phase:                "running",
			LastSuccessfulPollAt: *nowMS,
			MaxFreshnessLagMS:    60_000,
		}
	}
	repo := keyrepo.New(db)
	keys := freshkeys.New(repo, protector, freshkeys.WithClock(func() int64 { return *nowMS }), freshkeys.WithFreshnessProbe(fkProbe))
	svc := governance.New(db, governance.WithClock(func() int64 { return *nowMS }), governance.WithFreshnessProbe(probe))

	collectionStart := *nowMS - 100_000
	if _, err := db.Exec(`insert into settings (key, value, updated_at_ms) values ('fresh_usage_collection_started_at_ms', ?, 1)`, collectionStart); err != nil {
		t.Fatal(err)
	}

	makeKey := func(name string) (freshkeys.Key, string) {
		reqID, _ := identity.NewAPIKeyID()
		created, _, err := keys.CreateNamed(ctx, string(reqID), name)
		if err != nil {
			t.Fatalf("CreateNamed %s: %v", name, err)
		}
		rec, err := repo.ByID(ctx, created.Key.ID)
		if err != nil || rec == nil {
			t.Fatalf("ByID %s: %v", name, err)
		}
		if _, err := db.Exec(`insert into gateway_api_key_source_bindings
			(api_key_id, runtime_identity, api_key_hash, first_seen_at_ms, last_seen_at_ms, retired_at_ms)
			values (?, 'managed-runtime-1', ?, ?, ?, null)`,
			string(created.Key.ID), rec.Hash, *nowMS, *nowMS); err != nil {
			t.Fatalf("insert source binding %s: %v", name, err)
		}
		return created.Key, rec.Hash
	}

	kWatcher, _ := makeKey("Watcher Key")
	k1, _ := makeKey("Revoked LastSeen Skewed")
	k2, hash2 := makeKey("Revoked Inflight Stale")
	k3, hash3 := makeKey("Removed Then Revoked")

	durRolling := int64(50_000)

	// Scenario 1: Key revoked while in pool with last_seen_at_ms > o.CompletedAtMS:
	// mapped events up to retired_at_ms are still counted toward the pool.
	pool1, err := svc.CreatePool(ctx, governance.CreatePoolRequest{
		Name: "Pool LastSeen Skewed",
		Rules: []governance.QuotaRuleInput{{
			Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementSoft,
			Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone,
			LimitValue: 1,
			Window:     governance.WindowInput{Kind: resourcepolicy.WindowRolling, DurationMS: &durRolling},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	tBase := *nowMS
	if _, err := svc.AddPoolMember(ctx, string(pool1.ID), string(kWatcher.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddPoolMember(ctx, string(pool1.ID), string(k1.ID)); err != nil {
		t.Fatal(err)
	}
	// Advance source binding last_seen_at_ms to tBase+8000 (above o.CompletedAtMS = tBase+6000)
	// and record a mapped event at tBase+7500 (still < retired_at_ms = tBase+8001).
	if _, err := db.Exec(`update gateway_api_key_source_bindings set last_seen_at_ms = ? where api_key_id = ? and retired_at_ms is null`,
		tBase+8000, string(k1.ID)); err != nil {
		t.Fatal(err)
	}
	seedGovernanceUsageEvent(t, db, 101, k1.ID, tBase+7500, "gpt-4o", 100)
	op1, _ := identity.NewAPIKeyID()
	if err := repo.BeginOperation(ctx, keyrepo.Operation{
		ID:            string(op1),
		Revision:      1,
		Mode:          "revoke",
		TargetID:      string(k1.ID),
		RunID:         "run-rev-1",
		Generation:    "gen-rev-1",
		Outcome:       keyrepo.OutcomeCommitted,
		Steps:         []keyrepo.KeyStep{{Name: "revoke", State: "observed"}},
		CreatedAtMS:   tBase + 6000,
		CompletedAtMS: tBase + 6000,
	}); err != nil {
		t.Fatalf("BeginOperation revoke k1: %v", err)
	}
	var retiredAt1, leftAt1 int64
	var closedByRev1 int
	if err := db.QueryRow(`select retired_at_ms from gateway_api_key_source_bindings where api_key_id = ?`, string(k1.ID)).Scan(&retiredAt1); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`select coalesce(left_at_ms, 0), closed_by_revocation from gateway_shared_quota_pool_membership_history where pool_id = ? and api_key_id = ?`,
		string(pool1.ID), string(k1.ID)).Scan(&leftAt1, &closedByRev1); err != nil {
		t.Fatal(err)
	}
	if retiredAt1 != tBase+8001 || leftAt1 < retiredAt1 || closedByRev1 != 1 {
		t.Fatalf("revoked pool1 history = (leftAt=%d, retiredAt=%d, closedByRev=%d), want leftAt >= %d and closedByRev=1",
			leftAt1, retiredAt1, closedByRev1, retiredAt1)
	}
	*nowMS = tBase + 9000
	eff1, err := svc.GetKeyEffectivePolicy(ctx, kWatcher.ID, *nowMS)
	if err != nil {
		t.Fatal(err)
	}
	if len(eff1.SharedPools) < 1 || len(eff1.SharedPools[0].SoftHolds) != 1 || eff1.SharedPools[0].SoftHolds[0].Used != 1 {
		t.Fatalf("scenario 1 effective pool = %+v, want blocked used=1", eff1.SharedPools)
	}

	// Scenario 2: Key revoked while in pool with post-revocation in-flight 'stale' event
	// (timestamp_ms > retired_at_ms): counted toward pool's Soft quota in BOTH BuildPolicySnapshot and GetKeyEffectivePolicy!
	*nowMS = tBase + 10_000
	pool2, err := svc.CreatePool(ctx, governance.CreatePoolRequest{
		Name: "Pool Inflight Stale",
		Rules: []governance.QuotaRuleInput{{
			Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementSoft,
			Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone,
			LimitValue: 1,
			Window:     governance.WindowInput{Kind: resourcepolicy.WindowRolling, DurationMS: &durRolling},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddPoolMember(ctx, string(pool2.ID), string(kWatcher.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddPoolMember(ctx, string(pool2.ID), string(k2.ID)); err != nil {
		t.Fatal(err)
	}
	op2, _ := identity.NewAPIKeyID()
	if err := repo.BeginOperation(ctx, keyrepo.Operation{
		ID:            string(op2),
		Revision:      1,
		Mode:          "revoke",
		TargetID:      string(k2.ID),
		RunID:         "run-rev-2",
		Generation:    "gen-rev-2",
		Outcome:       keyrepo.OutcomeCommitted,
		Steps:         []keyrepo.KeyStep{{Name: "revoke", State: "observed"}},
		CreatedAtMS:   tBase + 11_000,
		CompletedAtMS: tBase + 11_000,
	}); err != nil {
		t.Fatalf("BeginOperation revoke k2: %v", err)
	}
	// Post-revocation streaming completion at tBase+12000 > retired_at_ms (tBase+11000).
	seedGovernanceStaleOrAmbiguousEvent(t, db, 102, "stale", hash2, tBase+12_000, "gpt-4o", 200)
	*nowMS = tBase + 13_000
	eff2, err := svc.GetKeyEffectivePolicy(ctx, kWatcher.ID, *nowMS)
	if err != nil {
		t.Fatal(err)
	}
	var foundPool2 *governance.EffectivePoolView
	for i := range eff2.SharedPools {
		if eff2.SharedPools[i].PoolID == pool2.ID {
			foundPool2 = &eff2.SharedPools[i]
			break
		}
	}
	if foundPool2 == nil || len(foundPool2.SoftHolds) != 1 || foundPool2.SoftHolds[0].State != "blocked" || foundPool2.SoftHolds[0].Used != 1 {
		t.Fatalf("scenario 2 effective pool2 = %+v, want blocked used=1 from post-revocation stale event", foundPool2)
	}

	// Scenario 3: Key removed via RemovePoolMember at t=2000, later makes mapped request at t=3000 outside pool,
	// then revoked at t=5000 with post-revocation stale event at t=6000:
	// closed_by_revocation == 0, so neither t=3000 nor t=6000 is attributed to pool3!
	*nowMS = tBase + 1_000
	pool3, err := svc.CreatePool(ctx, governance.CreatePoolRequest{
		Name: "Pool Active Removal Not Revoked",
		Rules: []governance.QuotaRuleInput{{
			Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementSoft,
			Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone,
			LimitValue: 1,
			Window:     governance.WindowInput{Kind: resourcepolicy.WindowRolling, DurationMS: &durRolling},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddPoolMember(ctx, string(pool3.ID), string(kWatcher.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddPoolMember(ctx, string(pool3.ID), string(k3.ID)); err != nil {
		t.Fatal(err)
	}
	*nowMS = tBase + 2_000
	if err := svc.RemovePoolMember(ctx, string(pool3.ID), string(k3.ID)); err != nil {
		t.Fatal(err)
	}
	// Mapped request outside pool at tBase+3000.
	seedGovernanceUsageEvent(t, db, 103, k3.ID, tBase+3_000, "gpt-4o", 100)
	// Revoke k3 later at tBase+5000, then stale completion at tBase+6000.
	op3, _ := identity.NewAPIKeyID()
	if err := repo.BeginOperation(ctx, keyrepo.Operation{
		ID:            string(op3),
		Revision:      1,
		Mode:          "revoke",
		TargetID:      string(k3.ID),
		RunID:         "run-rev-3",
		Generation:    "gen-rev-3",
		Outcome:       keyrepo.OutcomeCommitted,
		Steps:         []keyrepo.KeyStep{{Name: "revoke", State: "observed"}},
		CreatedAtMS:   tBase + 5_000,
		CompletedAtMS: tBase + 5_000,
	}); err != nil {
		t.Fatalf("BeginOperation revoke k3: %v", err)
	}
	seedGovernanceStaleOrAmbiguousEvent(t, db, 104, "stale", hash3, tBase+6_000, "gpt-4o", 100)

	var closedByRev3 int
	if err := db.QueryRow(`select closed_by_revocation from gateway_shared_quota_pool_membership_history where pool_id = ? and api_key_id = ?`,
		string(pool3.ID), string(k3.ID)).Scan(&closedByRev3); err != nil {
		t.Fatal(err)
	}
	if closedByRev3 != 0 {
		t.Fatalf("actively removed pool3 closed_by_revocation = %d, want 0", closedByRev3)
	}

	*nowMS = tBase + 13_000
	eff3, err := svc.GetKeyEffectivePolicy(ctx, kWatcher.ID, *nowMS)
	if err != nil {
		t.Fatal(err)
	}
	var foundPool3 *governance.EffectivePoolView
	for i := range eff3.SharedPools {
		if eff3.SharedPools[i].PoolID == pool3.ID {
			foundPool3 = &eff3.SharedPools[i]
			break
		}
	}
	if foundPool3 == nil || len(foundPool3.SoftHolds) != 0 || foundPool3.QuotaRules[0].Used == nil || *foundPool3.QuotaRules[0].Used != 0 {
		t.Fatalf("scenario 3 effective pool3 = %+v, want clear used=0 (excluding post-removal mapped & stale)", foundPool3)
	}

	snap, err := keys.BuildPolicySnapshot(ctx, "inst-rev", "gen-rev")
	if err != nil {
		t.Fatal(err)
	}
	snapByID := make(map[string]freshkeys.PolicySnapshotPool, len(snap.Pools))
	for _, p := range snap.Pools {
		snapByID[p.PoolID] = p
	}
	if p1 := snapByID[string(pool1.ID)]; len(p1.SoftQuota) != 1 || p1.SoftQuota[0].State != "blocked" || p1.SoftQuota[0].Used != 1 {
		t.Fatalf("scenario 1 snapshot pool1 = %+v, want blocked used=1", p1)
	}
	if p2 := snapByID[string(pool2.ID)]; len(p2.SoftQuota) != 1 || p2.SoftQuota[0].State != "blocked" || p2.SoftQuota[0].Used != 1 {
		t.Fatalf("scenario 2 snapshot pool2 = %+v, want blocked used=1", p2)
	}
	if p3 := snapByID[string(pool3.ID)]; len(p3.SoftQuota) != 0 {
		t.Fatalf("scenario 3 snapshot pool3 = %+v, want empty SoftQuota", p3)
	}
}

func TestEmptyPoolWithPostCollectionHistoryPersistsFirstUseAnchorAndAvoidsCoverageBlock(t *testing.T) {
	ctx := context.Background()
	db, _, _, nowMS := openGovernanceTestEnv(t)
	collectionStart := int64(10_000)
	*nowMS = 11_000

	protector, err := security.NewProtector([]byte("governance-service-test-key-32!!"))
	if err != nil {
		t.Fatal(err)
	}
	probe := func(context.Context) quotaevaluation.UsageFreshnessSnapshot {
		return quotaevaluation.UsageFreshnessSnapshot{
			Present:              true,
			Phase:                "running",
			LastSuccessfulPollAt: *nowMS,
			MaxFreshnessLagMS:    60_000,
		}
	}
	fkProbe := func(context.Context) freshkeys.UsageFreshnessSnapshot {
		return freshkeys.UsageFreshnessSnapshot{
			Present:              true,
			Phase:                "running",
			LastSuccessfulPollAt: *nowMS,
			MaxFreshnessLagMS:    60_000,
		}
	}
	keys := freshkeys.New(keyrepo.New(db), protector, freshkeys.WithClock(func() int64 { return *nowMS }), freshkeys.WithFreshnessProbe(fkProbe))
	svc := governance.New(db, governance.WithClock(func() int64 { return *nowMS }), governance.WithFreshnessProbe(probe))

	if _, err := db.Exec(`insert into settings (key, value, updated_at_ms) values ('fresh_usage_collection_started_at_ms', ?, 1)`, collectionStart); err != nil {
		t.Fatal(err)
	}

	req1, _ := identity.NewAPIKeyID()
	k1, _, err := keys.CreateNamed(ctx, string(req1), "Departing FirstUse Key")
	if err != nil {
		t.Fatal(err)
	}
	durFirstUse := int64(30_000)
	pool, err := svc.CreatePool(ctx, governance.CreatePoolRequest{
		Name: "Empty Post-Collection FirstUse Pool",
		Rules: []governance.QuotaRuleInput{{
			Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementSoft,
			Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone,
			LimitValue: 2,
			Window:     governance.WindowInput{Kind: resourcepolicy.WindowFirstUse, DurationMS: &durFirstUse},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	*nowMS = 12_000
	if _, err := svc.AddPoolMember(ctx, string(pool.ID), string(k1.Key.ID)); err != nil {
		t.Fatal(err)
	}
	seedGovernanceUsageEvent(t, db, 201, k1.Key.ID, 12_500, "gpt-4o", 100)
	*nowMS = 13_000
	if err := svc.RemovePoolMember(ctx, string(pool.ID), string(k1.Key.ID)); err != nil {
		t.Fatal(err)
	}

	*nowMS = 13_500
	snap, err := keys.BuildPolicySnapshot(ctx, "inst-empty-hist", "gen-empty-hist")
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Pools) != 1 {
		t.Fatalf("snapshot pools len = %d, want 1", len(snap.Pools))
	}
	if len(snap.Pools[0].SoftQuota) != 0 {
		t.Fatalf("empty pool with post-collection first_use spend SoftQuota = %+v, want empty (not coverage_blocked)", snap.Pools[0].SoftQuota)
	}

	var anchorMS int64
	if err := db.QueryRow(`select first_used_at_ms from gateway_quota_first_use_anchors where subject_type='pool' and subject_id=? and basis='all'`,
		string(pool.ID)).Scan(&anchorMS); err != nil {
		t.Fatalf("expected persisted pool first_use anchor: %v", err)
	}
	if anchorMS != 12_500 {
		t.Fatalf("persisted pool first_use anchor = %d, want 12500", anchorMS)
	}
}

func TestLiveMemberOpenPreCollectionHistoryMarksPoolCoverageBlocked(t *testing.T) {
	ctx := context.Background()
	db, _, _, nowMS := openGovernanceTestEnv(t)
	collectionStart := int64(10_000)
	*nowMS = 12_000

	protector, err := security.NewProtector([]byte("governance-service-test-key-32!!"))
	if err != nil {
		t.Fatal(err)
	}
	probe := func(context.Context) quotaevaluation.UsageFreshnessSnapshot {
		return quotaevaluation.UsageFreshnessSnapshot{
			Present:              true,
			Phase:                "running",
			LastSuccessfulPollAt: *nowMS,
			MaxFreshnessLagMS:    60_000,
		}
	}
	fkProbe := func(context.Context) freshkeys.UsageFreshnessSnapshot {
		return freshkeys.UsageFreshnessSnapshot{
			Present:              true,
			Phase:                "running",
			LastSuccessfulPollAt: *nowMS,
			MaxFreshnessLagMS:    60_000,
		}
	}
	keys := freshkeys.New(keyrepo.New(db), protector, freshkeys.WithClock(func() int64 { return *nowMS }), freshkeys.WithFreshnessProbe(fkProbe))
	svc := governance.New(db, governance.WithClock(func() int64 { return *nowMS }), governance.WithFreshnessProbe(probe))

	if _, err := db.Exec(`insert into settings (key, value, updated_at_ms) values ('fresh_usage_collection_started_at_ms', ?, 1)`, collectionStart); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`update gateway_usage_identity_projection_state set status='ready', last_processed_event_id=0 where state_name='canonical_identity_v1'`); err != nil {
		t.Fatal(err)
	}

	req1, _ := identity.NewAPIKeyID()
	k1, _, err := keys.CreateNamed(ctx, string(req1), "Skewed History Live Key")
	if err != nil {
		t.Fatal(err)
	}
	pool, err := svc.CreatePool(ctx, governance.CreatePoolRequest{
		Name: "Open PreCollection History Pool",
		Rules: []governance.QuotaRuleInput{{
			Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementSoft,
			Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone,
			LimitValue: 5,
			Window:     governance.WindowInput{Kind: resourcepolicy.WindowLifetime},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddPoolMember(ctx, string(pool.ID), string(k1.Key.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`update gateway_shared_quota_pool_membership_history set joined_at_ms = ? where pool_id = ? and api_key_id = ?`,
		collectionStart-1000, string(pool.ID), string(k1.Key.ID)); err != nil {
		t.Fatal(err)
	}

	eff, err := svc.GetKeyEffectivePolicy(ctx, k1.Key.ID, *nowMS)
	if err != nil {
		t.Fatal(err)
	}
	if len(eff.SharedPools) != 1 || len(eff.SharedPools[0].SoftHolds) != 1 ||
		eff.SharedPools[0].SoftHolds[0].State != "coverage_blocked" || eff.SharedPools[0].SoftHolds[0].Reason != "collection_started_after_window" {
		t.Fatalf("effective skewed open history = %+v, want coverage_blocked(collection_started_after_window)", eff.SharedPools)
	}
	snap, err := keys.BuildPolicySnapshot(ctx, "inst-skew", "gen-skew")
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Pools) != 1 || len(snap.Pools[0].SoftQuota) != 1 ||
		snap.Pools[0].SoftQuota[0].State != "coverage_blocked" || snap.Pools[0].SoftQuota[0].Reason != "collection_started_after_window" {
		t.Fatalf("snapshot skewed open history = %+v, want coverage_blocked(collection_started_after_window)", snap.Pools)
	}
}
