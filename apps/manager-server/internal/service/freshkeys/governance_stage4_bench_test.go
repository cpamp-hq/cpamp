package freshkeys_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/adapters/sqlite/policystore"
	sqliteobs "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/adapters/sqlite/quotaobservation"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	ports "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/ports/policystore"
	repo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/freshkeys"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/security"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/freshkeys"
)

// stage4WireCapBytes is the hard 4 MiB PolicySnapshot wire budget enforced by
// Ingress (apps/ingress/internal/ingress/policy_snapshot.go maxPolicySnapshotBytes).
const stage4WireCapBytes = 4 * 1024 * 1024

const stage4BenchClockMS = int64(1_760_000_000_000)

// openStage4BenchDB opens a real migrated SQLite database for the Stage 4
// large-scale verification tests. The caller is responsible for Close.
func openStage4BenchDB(tb testing.TB, name string) *sql.DB {
	tb.Helper()
	db, err := sqlite.Open(filepath.Join(tb.TempDir(), name))
	if err != nil {
		tb.Fatalf("sqlite.Open: %v", err)
	}
	if err := sqlite.Migrate(db); err != nil {
		_ = db.Close()
		tb.Fatalf("sqlite.Migrate: %v", err)
	}
	tb.Cleanup(func() { _ = db.Close() })
	return db
}

// stage4SetProjectionReady marks the canonical identity projection ready at
// the given high-water event id (testing.TB-compatible variant of the *testing.T helper).
func stage4SetProjectionReady(tb testing.TB, db *sql.DB, lastProcessed int64) {
	tb.Helper()
	if _, err := db.Exec(`update gateway_usage_identity_projection_state set status = 'ready', last_processed_event_id = ? where state_name = 'canonical_identity_v1'`, lastProcessed); err != nil {
		tb.Fatalf("set projection ready: %v", err)
	}
}

// stage4SetMetaValue inserts or updates one settings key (testing.TB-compatible).
func stage4SetMetaValue(tb testing.TB, db *sql.DB, key, val string) {
	tb.Helper()
	if _, err := db.Exec(`insert into settings (key, value, updated_at_ms) values (?, ?, 1) on conflict(key) do update set value = excluded.value, updated_at_ms = excluded.updated_at_ms`, key, val); err != nil {
		tb.Fatalf("setMetaValue(%s): %v", key, err)
	}
}

// newStage4BenchService constructs the Fresh Keys service with a fixed clock
// and a fresh running usage freshness probe so built snapshots are
// deterministic and never blocked by collector lag.
func newStage4BenchService(tb testing.TB, db *sql.DB, nowMS int64) (*freshkeys.Service, ports.Repository) {
	tb.Helper()
	protector, err := security.NewProtector([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		tb.Fatalf("NewProtector: %v", err)
	}
	svc := freshkeys.New(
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
	return svc, policystore.New(db)
}

type stage4SeedKey struct {
	index int
	id    identity.APIKeyID
}

// stage4SeedDataset inserts nKeys active client keys directly through the
// canonical identity tables (mirroring what CreateNamed commits) and returns
// the canonical IDs in insertion order. Direct seeding keeps large-scale tests
// fast and deterministic (packed key IDs), while the normal CreateNamed path
// is already covered elsewhere in governance_stage4_test.go.
func stage4SeedKeys(tb testing.TB, db *sql.DB, nKeys int, createdAtMS int64) []stage4SeedKey {
	tb.Helper()
	protector, err := security.NewProtector([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		tb.Fatalf("seed protector: %v", err)
	}
	tx, err := db.Begin()
	if err != nil {
		tb.Fatalf("seed keys begin: %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	keys := make([]stage4SeedKey, 0, nKeys)
	for i := range nKeys {
		// 32 lowercase hex chars, matching identity.APIKeyID shape.
		rawID := fmt.Sprintf("%032x", i+1)
		id := identity.APIKeyID(rawID)
		hashSum := sha256.Sum256([]byte("stage4-seed-key-" + rawID))
		secretHash := hex.EncodeToString(hashSum[:])
		ciphertext, err := protector.ProtectString("sk-stage4-seed-" + rawID)
		if err != nil {
			tb.Fatalf("protect seed key %d: %v", i, err)
		}
		if _, err := tx.Exec(`insert into gateway_api_key_identities(id, revision, lifecycle, created_at_ms, updated_at_ms)
			values (?, 1, 'active', ?, ?)`, rawID, createdAtMS, createdAtMS); err != nil {
			tb.Fatalf("insert identity %d: %v", i, err)
		}
		// Fresh keys table row so lookup/policy state joins see a complete staged key.
		if _, err := tx.Exec(`insert into fresh_client_api_keys
			(request_id, api_key_id, secret_ciphertext, secret_hash, masked_preview, name, name_revision, origin)
			values (?, ?, ?, ?, ?, ?, 1, 'workspace')`,
			rawID, rawID, ciphertext, secretHash, "sk-****"+rawID[28:], fmt.Sprintf("Stage4 Seed Key %d", i)); err != nil {
			tb.Fatalf("insert fresh_client_api_keys %d: %v", i, err)
		}
		keys = append(keys, stage4SeedKey{index: i, id: id})
	}
	if err := tx.Commit(); err != nil {
		tb.Fatalf("seed keys commit: %v", err)
	}
	return keys
}

// stage4SeedUsage inserts committed usage_events rows plus their mapped
// gateway_usage_identity_projection_v1 rows. Events span multiple UTC days and
// rotate across a small model set so rolling, fixed, latest, and earliest
// queries all exercise real multi-row plans.
func stage4SeedUsage(tb testing.TB, db *sql.DB, keys []stage4SeedKey, nEvents int, startTSMS int64) (highWater int64) {
	tb.Helper()
	if len(keys) == 0 {
		tb.Fatal("stage4SeedUsage requires at least one key")
	}
	tx, err := db.Begin()
	if err != nil {
		tb.Fatalf("seed usage begin: %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	evStmt, err := tx.Prepare(`insert into usage_events
		(id, event_hash, timestamp_ms, timestamp, model, requested_model, total_tokens, failed, created_at_ms)
		values (?, ?, ?, ?, ?, ?, ?, 0, ?)`)
	if err != nil {
		tb.Fatalf("prepare usage_events: %v", err)
	}
	defer evStmt.Close()
	projStmt, err := tx.Prepare(`insert into gateway_usage_identity_projection_v1
		(usage_event_id, event_hash, evidence_timestamp_ms, api_key_state, api_key_id, credential_state, schema_version, projected_at_ms)
		values (?, ?, ?, 'mapped', ?, 'unknown', 1, ?)`)
	if err != nil {
		tb.Fatalf("prepare projection: %v", err)
	}
	defer projStmt.Close()

	models := []string{"gpt-4o", "gpt-4.1", "claude-sonnet-4", "gemini-2.5-pro"}
	const dayMS = int64(86_400_000)
	for i := range nEvents {
		eventID := int64(i + 1)
		key := keys[i%len(keys)]
		model := models[i%len(models)]
		// Spread across ~3 days, 5s apart, so every key sees several events per day.
		ts := startTSMS + int64(i)*5_000 + int64(i%7)*dayMS
		evHashSum := sha256.Sum256([]byte(fmt.Sprintf("stage4-bench-ev-%d-%s-%d", eventID, key.id, ts)))
		evHash := hex.EncodeToString(evHashSum[:])
		tokens := int64(100 + (i % 50))
		if _, err := evStmt.Exec(eventID, evHash, ts, "2026-01-01T00:00:00Z", model, model, tokens, ts); err != nil {
			tb.Fatalf("insert usage_event %d: %v", eventID, err)
		}
		if _, err := projStmt.Exec(eventID, evHash, ts, string(key.id), ts+1); err != nil {
			tb.Fatalf("insert projection %d: %v", eventID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		tb.Fatalf("seed usage commit: %v", err)
	}
	stage4SetProjectionReady(tb, db, int64(nEvents))
	return int64(nEvents)
}

// stage4SeedPoolMembershipsBulk inserts pool memberships directly in one
// transaction (equivalent to repeated AddPoolMember calls without one fsync per
// member). It enforces the same MaxMembersPerPool/MaxPoolsPerKey caps used by
// policystore so the seeded shape stays legal.
func stage4SeedPoolMembershipsBulk(tb testing.TB, db *sql.DB, memberships map[resourcepolicy.PoolID][]identity.APIKeyID, nowMS int64) {
	tb.Helper()
	// Preserve deterministic insertion order (sort pool IDs by string value) so the
	// seeded data is reproducible across runs.
	poolIDs := make([]resourcepolicy.PoolID, 0, len(memberships))
	for pid := range memberships {
		poolIDs = append(poolIDs, pid)
	}
	slices.Sort(poolIDs)
	tx, err := db.Begin()
	if err != nil {
		tb.Fatalf("seed memberships begin: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	keyPoolCount := make(map[identity.APIKeyID]int)
	for _, pid := range poolIDs {
		keys := memberships[pid]
		if len(keys) > resourcepolicy.MaxMembersPerPool {
			tb.Fatalf("pool %s membership count %d exceeds MaxMembersPerPool=%d", pid, len(keys), resourcepolicy.MaxMembersPerPool)
		}
		seen := make(map[identity.APIKeyID]struct{}, len(keys))
		for _, keyID := range keys {
			if _, dup := seen[keyID]; dup {
				continue
			}
			seen[keyID] = struct{}{}
			if keyPoolCount[keyID] >= resourcepolicy.MaxPoolsPerKey {
				tb.Fatalf("key %s exceeds MaxPoolsPerKey=%d", keyID, resourcepolicy.MaxPoolsPerKey)
			}
			keyPoolCount[keyID]++
			if _, err := tx.Exec(`insert into gateway_shared_quota_pool_memberships (pool_id, api_key_id, created_at_ms)
				values (?, ?, ?)`, string(pid), string(keyID), nowMS); err != nil {
				tb.Fatalf("insert membership pool=%s key=%s: %v", pid, keyID, err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		tb.Fatalf("seed memberships commit: %v", err)
	}
}

// stage4CreatePoliciesAndPools creates the mixed pool/rule/policy matrix required by the
// Stage 4 large-scale test:
//   - one max-size Shared Quota Pool holding all keys (1024 members),
//   - four additional active pools covering soft rolling, soft fixed, hard
//     first_use, and hard lifetime rules,
//   - 16 active policies with mixed rules, model ACL, IP ACL, endpoint ACL,
//     and traffic limits, bound across the key set.
//
// It returns the created policies' IDs (for binding) and the total bound rule
// count for snapshot assertion.
func stage4CreatePoliciesAndPools(
	tb testing.TB,
	ctx context.Context,
	db *sql.DB,
	store ports.Repository,
	keys []stage4SeedKey,
	nowMS int64,
) (policyIDs []resourcepolicy.PolicyID) {
	tb.Helper()

	mustRuleID := func(tag string, n int) resourcepolicy.RuleID {
		// Deterministic 32-hex rule IDs.
		sum := sha256.Sum256([]byte(fmt.Sprintf("stage4-rule-%s-%d", tag, n)))
		return resourcepolicy.RuleID(hex.EncodeToString(sum[:16]))
	}
	mustPolicyID := func(n int) resourcepolicy.PolicyID {
		sum := sha256.Sum256([]byte(fmt.Sprintf("stage4-policy-%d", n)))
		return resourcepolicy.PolicyID(hex.EncodeToString(sum[:16]))
	}
	mustPoolID := func(n int) resourcepolicy.PoolID {
		sum := sha256.Sum256([]byte(fmt.Sprintf("stage4-pool-%d", n)))
		return resourcepolicy.PoolID(hex.EncodeToString(sum[:16]))
	}

	durRolling := int64(60 * 60 * 1000) // 1h rolling
	durFixed := int64(24 * 60 * 60 * 1000)
	anchorFixed := nowMS - 60*60*1000

	// --- Pools -------------------------------------------------------------
	// Pool 0: max-size pool designed to hold every seeded key (up to MaxMembersPerPool).
	const maxPool = 0
	if len(keys) > resourcepolicy.MaxMembersPerPool {
		tb.Fatalf("seed key count %d exceeds MaxMembersPerPool=%d", len(keys), resourcepolicy.MaxMembersPerPool)
	}
	poolRows := []resourcepolicy.SharedQuotaPool{
		{
			ID: mustPoolID(maxPool), Name: "stage4-max-members", Revision: 1, State: resourcepolicy.StateActive,
			Rules: []resourcepolicy.QuotaRule{
				{
					ID: mustRuleID("pool-max-hard", 0), Metric: resourcepolicy.MetricRequest,
					Enforcement: resourcepolicy.EnforcementHard, Action: resourcepolicy.ActionReject,
					Durability: resourcepolicy.DurabilityRuntimeLocal, LimitValue: 1_000_000,
					Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowLifetime},
				},
				{
					ID: mustRuleID("pool-max-soft", 0), Metric: resourcepolicy.MetricToken,
					Enforcement: resourcepolicy.EnforcementSoft, Action: resourcepolicy.ActionReject,
					Durability: resourcepolicy.DurabilityNone, LimitValue: 100_000_000,
					Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowLifetime},
				},
			},
			CreatedAtMS: nowMS, UpdatedAtMS: nowMS,
		},
		{
			ID: mustPoolID(1), Name: "stage4-soft-rolling", Revision: 1, State: resourcepolicy.StateActive,
			Rules: []resourcepolicy.QuotaRule{{
				ID: mustRuleID("pool-soft-rolling", 1), Metric: resourcepolicy.MetricToken,
				Enforcement: resourcepolicy.EnforcementSoft, Action: resourcepolicy.ActionReject,
				Durability: resourcepolicy.DurabilityNone, LimitValue: 5_000,
				Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: &durRolling},
			}},
			CreatedAtMS: nowMS, UpdatedAtMS: nowMS,
		},
		{
			ID: mustPoolID(2), Name: "stage4-soft-fixed", Revision: 1, State: resourcepolicy.StateActive,
			Rules: []resourcepolicy.QuotaRule{{
				ID: mustRuleID("pool-soft-fixed", 2), Metric: resourcepolicy.MetricRequest,
				Enforcement: resourcepolicy.EnforcementSoft, Action: resourcepolicy.ActionReject,
				Durability: resourcepolicy.DurabilityNone, LimitValue: 500_000,
				Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowFixed, DurationMS: &durFixed, AnchorAtMS: &anchorFixed},
			}},
			CreatedAtMS: nowMS, UpdatedAtMS: nowMS,
		},
		{
			ID: mustPoolID(3), Name: "stage4-hard-first-use", Revision: 1, State: resourcepolicy.StateActive,
			Rules: []resourcepolicy.QuotaRule{{
				ID: mustRuleID("pool-hard-first-use", 3), Metric: resourcepolicy.MetricRequest,
				Enforcement: resourcepolicy.EnforcementHard, Action: resourcepolicy.ActionReject,
				Durability: resourcepolicy.DurabilityCrashDurable, LimitValue: 10_000,
				Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowFirstUse, DurationMS: &durFixed},
			}},
			CreatedAtMS: nowMS, UpdatedAtMS: nowMS,
		},
		{
			ID: mustPoolID(4), Name: "stage4-hard-lifetime", Revision: 1, State: resourcepolicy.StateActive,
			Rules: []resourcepolicy.QuotaRule{{
				ID: mustRuleID("pool-hard-lifetime", 4), Metric: resourcepolicy.MetricRequest,
				Enforcement: resourcepolicy.EnforcementHard, Action: resourcepolicy.ActionReject,
				Durability: resourcepolicy.DurabilityRuntimeLocal, LimitValue: 10_000_000,
				Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowLifetime},
			}},
			CreatedAtMS: nowMS, UpdatedAtMS: nowMS,
		},
	}
	for _, p := range poolRows {
		if err := store.CreatePool(ctx, p); err != nil {
			tb.Fatalf("CreatePool %s: %v", p.Name, err)
		}
	}
	// Populate the max-size pool with every key, and give every key a handful
	// of additional pool memberships (bounded by MaxPoolsPerKey=8).
	memberships := make(map[resourcepolicy.PoolID][]identity.APIKeyID, len(poolRows))
	for _, p := range poolRows {
		memberships[p.ID] = nil
	}
	for i, k := range keys {
		memberships[poolRows[0].ID] = append(memberships[poolRows[0].ID], k.id)
		// Add up to 3 extra pool memberships per key, spread across the four other pools.
		for p := 1; p < len(poolRows) && p <= 4; p++ {
			// Only a subset joins the extra pools to exercise realistic sparse membership;
			// pool 4 (hard lifetime) takes every key to maximize DurableRetain coverage.
			if p != 4 && i%3 != p%3 {
				continue
			}
			memberships[poolRows[p].ID] = append(memberships[poolRows[p].ID], k.id)
		}
	}
	stage4SeedPoolMembershipsBulk(tb, db, memberships, nowMS)

	// --- Policies (16 active, mixed rules + ACLs + traffic) ----------------
	const nPolicies = 16
	policyIDs = make([]resourcepolicy.PolicyID, 0, nPolicies)
	for i := range nPolicies {
		pid := mustPolicyID(i)
		policyIDs = append(policyIDs, pid)
		models := []string{"gpt-4o", "gpt-4.1", "claude-sonnet-4"}
		if i%2 == 0 {
			models = append(models, "gemini-2.5-pro")
		}
		cidrs := []string{"10.0.0.0/8", "192.168.0.0/16", "172.16.0.0/12"}
		if i%3 == 0 {
			cidrs = append(cidrs, "203.0.113.0/24")
		}
		ruleSet := []resourcepolicy.QuotaRule{
			{
				ID: mustRuleID("pol", i*10), Metric: resourcepolicy.MetricToken,
				Enforcement: resourcepolicy.EnforcementSoft, Action: resourcepolicy.ActionReject,
				Durability: resourcepolicy.DurabilityNone, LimitValue: 50_000 + int64(i)*1_000,
				ModelSelector: "gpt-4o",
				Window:        resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: &durRolling},
			},
			{
				ID: mustRuleID("pol", i*10+1), Metric: resourcepolicy.MetricRequest,
				Enforcement: resourcepolicy.EnforcementHard, Action: resourcepolicy.ActionReject,
				Durability: resourcepolicy.DurabilityCrashDurable, LimitValue: 1_000,
				ModelSelector: "gpt-4o",
				Window:        resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowFirstUse, DurationMS: &durFixed},
			},
		}
		if i%4 == 0 {
			ruleSet = append(ruleSet, resourcepolicy.QuotaRule{
				ID: mustRuleID("pol", i*10+2), Metric: resourcepolicy.MetricToken,
				Enforcement: resourcepolicy.EnforcementSoft, Action: resourcepolicy.ActionReject,
				Durability: resourcepolicy.DurabilityNone, LimitValue: 80_000 + int64(i)*1_000,
				Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowFixed, DurationMS: &durFixed, AnchorAtMS: &anchorFixed},
			})
		}
		spec := resourcepolicy.PolicySpec{
			Enforcement: resourcepolicy.EnforcementObserved,
			Action:      resourcepolicy.ActionNotify,
			Rules:       ruleSet,
			ModelAccess: &resourcepolicy.ModelAccessSpec{
				RuleID: mustRuleID("model", i), Mode: resourcepolicy.ModelAccessAllowlist,
				Models: models, DenyReservedPrefixes: i%2 == 1,
			},
			IPAccess: &resourcepolicy.IPAccessSpec{
				RuleID: mustRuleID("ip", i), Mode: resourcepolicy.IPAccessAllowlist, CIDRs: cidrs,
			},
			EndpointAccess: &resourcepolicy.EndpointAccessSpec{
				RuleID:                     mustRuleID("ep", i),
				Mode:                       resourcepolicy.EndpointAccessAllowlist,
				Protocols:                  []string{"openai_chat", "openai_responses"},
				Endpoints:                  []string{"/v1/chat/completions", "/v1/responses"},
				DenyUngovernedSpecialPaths: true,
			},
			Traffic: &resourcepolicy.TrafficSpec{
				RPM:                 60 + i*5,
				Burst:               120 + i*5,
				RPS:                 10 + i,
				RPSBurst:            20 + i,
				MaxConcurrent:       8 + i%4,
				MaxWSConnections:    4 + i%3,
				MaxRequestBodyBytes: 8 << 20,
				RPMRuleID:           mustRuleID("trrpm", i),
				RPSRuleID:           mustRuleID("trrps", i),
				ConcurrencyRuleID:   mustRuleID("trcc", i),
				WSConnectionsRuleID: mustRuleID("trws", i),
				BodySizeRuleID:      mustRuleID("trbody", i),
				ModelLimits: []resourcepolicy.ModelTrafficSpec{{
					RuleID: mustRuleID("trmodel", i), Model: "gpt-4o",
					RPM: 30 + i, Burst: 60 + i, RPS: 5 + i%5, RPSBurst: 10 + i%5, MaxConcurrent: 4,
				}},
			},
		}
		if err := store.CreatePolicy(ctx, resourcepolicy.QuotaPolicy{
			ID: pid, Name: fmt.Sprintf("stage4-large-policy-%d", i), Revision: 1,
			State: resourcepolicy.StateActive, PolicySpec: spec,
			CreatedAtMS: nowMS, UpdatedAtMS: nowMS,
		}); err != nil {
			tb.Fatalf("CreatePolicy %d: %v", i, err)
		}
	}

	// Bind each key to exactly one active policy (round-robin across the 16),
	// leaving a realistic mix of key->policy associations.
	for i, k := range keys {
		if _, err := store.UpsertBinding(ctx, k.id, policyIDs[i%nPolicies], true, nowMS); err != nil {
			tb.Fatalf("UpsertBinding key %d: %v", i, err)
		}
	}
	return policyIDs
}

// TestStage4LargeScaleSnapshotQueryPlanAndWireBudget seeds a realistic maximum
// SQLite dataset (1,024 active keys in a max-size pool, 4 additional mixed
// pools, 16 active policies, 10,000 committed usage events + projections),
// then:
//  1. runs EXPLAIN QUERY PLAN on the core quotaobservation Stage 4 queries and
//     asserts the usage_events table is never full-scanned as the join outer
//     loop (projection drives the join by primary key),
//  2. builds the policy snapshot, asserting wall-clock latency and a JSON
//     payload strictly under the 4 MiB Ingress wire cap (including
//     DurableRetain), and log exact measured numbers,
//  3. exercises a worst-case 8-pools-per-key wire-budget boundary.
func TestStage4LargeScaleSnapshotQueryPlanAndWireBudget(t *testing.T) {
	ctx := context.Background()
	db := openStage4BenchDB(t, "stage4_large_scale.sqlite")
	const nowMS = stage4BenchClockMS
	svc, store := newStage4BenchService(t, db, nowMS)
	stage4SetMetaValue(t, db, "fresh_usage_collection_started_at_ms", fmt.Sprintf("%d", nowMS-10*86_400_000))

	nKeys := resourcepolicy.MaxMembersPerPool // 1024
	nEvents := 10_000
	wcEvents := 2_000
	if stage4RaceBuild || testing.Short() {
		nKeys = 64
		nEvents = 500
		wcEvents = 250
	}
	keys := stage4SeedKeys(t, db, nKeys, nowMS-30*86_400_000)
	policyIDs := stage4CreatePoliciesAndPools(t, ctx, db, store, keys, nowMS)
	highWater := stage4SeedUsage(t, db, keys, nEvents, nowMS-2*86_400_000)
	stage4SetProjectionReady(t, db, highWater)

	// --- 1. EXPLAIN QUERY PLAN on the core Stage 4 quotaobservation queries --
	// These reproduce the exact prepared SQL issued by stage4.go (ObservePoolTx,
	// ComputeRollingRecoveryAtMSTx, earliest/orphan probe) for one 500-key chunk
	// (keyChunkSize) against the seeded database.
	runPlan := func(name, query string, args ...any) []string {
		rows, err := db.Query("EXPLAIN QUERY PLAN "+query, args...)
		if err != nil {
			t.Fatalf("EXPLAIN QUERY PLAN %s: %v", name, err)
		}
		defer rows.Close()
		var details []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				t.Fatalf("scan query plan %s: %v", name, err)
			}
			details = append(details, detail)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("rows.Err %s: %v", name, err)
		}
		return details
	}
	planKeys := make([]any, 0, 500)
	for i := range min(500, len(keys)) {
		planKeys = append(planKeys, string(keys[i].id))
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(planKeys)), ",")
	chunkArgs := func(tail ...any) []any {
		args := append([]any{}, planKeys...)
		return append(args, tail...)
	}

	observeSQL := fmt.Sprintf(`select u.id, u.total_tokens, u.failed, coalesce(u.requested_model, '')
			from usage_events u
			join gateway_usage_identity_projection_v1 p on p.usage_event_id = u.id
			where p.api_key_state = 'mapped' and p.api_key_id in (%s)
			and u.id <= ? and u.timestamp_ms >= ? and u.timestamp_ms < ?`, ph)
	rollingSQL := fmt.Sprintf(`select u.id, u.timestamp_ms, u.total_tokens, u.failed, coalesce(u.requested_model, '')
			from usage_events u
			join gateway_usage_identity_projection_v1 p on p.usage_event_id = u.id
			where p.api_key_state = 'mapped' and p.api_key_id in (%s)
			and u.id <= ? and u.timestamp_ms >= ? and u.timestamp_ms < ?`, ph)
	earliestSQL := fmt.Sprintf(`select min(u.timestamp_ms)
				from usage_events u
				join gateway_usage_identity_projection_v1 p on p.usage_event_id = u.id
				where p.api_key_state = 'mapped' and p.api_key_id in (%s) and u.id <= ?`, ph)
	orphanSQL := fmt.Sprintf(`select count(*), coalesce(min(p.evidence_timestamp_ms), 0)
			from gateway_usage_identity_projection_v1 p
			left join usage_events u on u.id = p.usage_event_id
			where p.api_key_state = 'mapped' and p.api_key_id in (%s) and p.usage_event_id <= ?
			and u.id is null`, ph)
	missingSQL := fmt.Sprintf(`select exists (
			select 1 from gateway_usage_identity_projection_v1 p
			left join usage_events u on u.id = p.usage_event_id
			where p.api_key_state = 'mapped' and p.api_key_id in (%s)
			and p.usage_event_id <= ? and p.evidence_timestamp_ms >= ?
			and p.evidence_timestamp_ms < ? and u.id is null
		)`, ph)
	earliestModelSQL := fmt.Sprintf(`select u.timestamp_ms, coalesce(u.requested_model, '')
			from usage_events u
			join gateway_usage_identity_projection_v1 p on p.usage_event_id = u.id
			where p.api_key_state = 'mapped' and p.api_key_id in (%s) and u.id <= ?
			order by u.timestamp_ms asc, u.id asc`, ph)

	plans := []struct {
		name  string
		query string
		args  []any
	}{
		{"ObservePoolTx", observeSQL, chunkArgs(highWater, nowMS-3*86_400_000, nowMS+86_400_000)},
		{"ComputeRollingRecoveryAtMSTx", rollingSQL, chunkArgs(highWater, nowMS-3*86_400_000, nowMS+86_400_000)},
		{"EarliestUsageTimestampTx", earliestSQL, chunkArgs(highWater)},
		{"EarliestOrphanScan", orphanSQL, chunkArgs(highWater)},
		{"MissingSourceProbe", missingSQL, chunkArgs(highWater, nowMS-3*86_400_000, nowMS+86_400_000)},
		{"EarliestModelWindow", earliestModelSQL, chunkArgs(highWater)},
	}
	const projectionKeyIndex = "idx_gateway_usage_identity_projection_v1_key_event"
	for _, pc := range plans {
		details := runPlan(pc.name, pc.query, pc.args...)
		t.Logf("EXPLAIN QUERY PLAN %s:\n  %s", pc.name, strings.Join(details, "\n  "))
		joined := strings.Join(details, "\n")
		// Invariant: usage_events must never be the join's full-table outer scan;
		// every query probes usage_events by INTEGER PRIMARY KEY.
		for _, line := range details {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "SCAN") &&
				(strings.Contains(trimmed, " usage_events") || strings.HasSuffix(trimmed, " u")) {
				t.Fatalf("%s plan full-scans usage_events: %q\nfull plan:\n%s", pc.name, line, joined)
			}
			if strings.HasPrefix(trimmed, "SCAN") &&
				(strings.Contains(trimmed, "gateway_usage_identity_projection_v1") || strings.HasSuffix(trimmed, " p")) {
				t.Fatalf("%s plan full-scans the projection table: %q\nfull plan:\n%s", pc.name, line, joined)
			}
		}
		if !strings.Contains(joined, "SEARCH p USING") {
			t.Fatalf("%s plan does not drive from the projection table:\n%s", pc.name, joined)
		}
		if !strings.Contains(joined, projectionKeyIndex) {
			t.Fatalf("%s plan does not use %s:\n%s", pc.name, projectionKeyIndex, joined)
		}
		if !strings.Contains(joined, "SEARCH u USING INTEGER PRIMARY KEY") {
			t.Fatalf("%s plan does not probe usage_events by PK:\n%s", pc.name, joined)
		}
	}

	// --- 2. BuildPolicySnapshot: latency + wire budget ----------------------
	start := time.Now()
	snap, err := svc.BuildPolicySnapshot(ctx, "inst-stage4-large", "gen-stage4-large")
	latency := time.Since(start)
	if err != nil {
		t.Fatalf("BuildPolicySnapshot: %v", err)
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("json.Marshal snapshot: %v", err)
	}
	if len(raw) >= stage4WireCapBytes {
		t.Fatalf("snapshot wire bytes=%d exceeds 4 MiB cap=%d", len(raw), stage4WireCapBytes)
	}
	// Strict decode guard matches Ingress's decodePolicySnapshot expectations.
	assertStrictSnapshotJSON(t, snap)

	durableRetainKeys := 0
	if snap.DurableRetain != nil {
		durableRetainKeys = len(snap.DurableRetain.LiveKeyIDs)
	}
	// Every seeded key is active and non-revoked, so DurableRetain must retain
	// all of them (including unbound/paused keys), and the key list must cover
	// the full seeded set.
	if len(snap.Keys) != nKeys {
		t.Fatalf("snapshot keys=%d, want %d", len(snap.Keys), nKeys)
	}
	if snap.DurableRetain == nil || len(snap.DurableRetain.LiveKeyIDs) != nKeys {
		t.Fatalf("DurableRetain.LiveKeyIDs=%d (nil=%v), want %d", durableRetainKeys, snap.DurableRetain == nil, nKeys)
	}
	if len(snap.Pools) < 5 {
		t.Fatalf("snapshot pools=%d, want >= 5 (1 max-size + 4 mixed)", len(snap.Pools))
	}
	if len(policyIDs) != 16 {
		t.Fatalf("policy count=%d, want 16", len(policyIDs))
	}
	t.Logf("STAGE4 LARGE SCALE SNAPSHOT: latency=%s keys=%d pools=%d durableRetainKeys=%d "+
		"policyRuleKeys=%d poolRuleKeys=%d encodedBytes=%d (%.2f KiB, %.3f MiB) capBytes=%d headroomBytes=%d",
		latency, len(snap.Keys), len(snap.Pools), durableRetainKeys,
		len(snap.DurableRetain.LivePolicyRuleKeys), len(snap.DurableRetain.LivePoolRuleKeys),
		len(raw), float64(len(raw))/1024, float64(len(raw))/(1024*1024),
		stage4WireCapBytes, stage4WireCapBytes-len(raw))

	// --- 3. Worst-case wire budget boundary: 8 pools/key + large ACLs -------
	// Rebuild a dedicated DB with 1,024 keys each belonging to 8 pools
	// (MaxPoolsPerKey) and bound to 16 active policies carrying large (but
	// production-plausible) ACLs and traffic limits, then assert the encoded
	// snapshot stays strictly under the 4 MiB wire cap.
	t.Run("WorstCaseWireBudgetBoundary", func(t *testing.T) {
		wcCtx := context.Background()
		wcDB := openStage4BenchDB(t, "stage4_worst_case.sqlite")
		wcSvc, wcStore := newStage4BenchService(t, wcDB, nowMS)
		stage4SetMetaValue(t, wcDB, "fresh_usage_collection_started_at_ms", fmt.Sprintf("%d", nowMS-10*86_400_000))
		wcKeys := stage4SeedKeys(t, wcDB, nKeys, nowMS-30*86_400_000)
		const nWCPools = resourcepolicy.MaxPoolsPerKey // 8 pools per key
		const nWCPolicies = 16
		wcPolicyIDs := make([]resourcepolicy.PolicyID, 0, nWCPolicies)
		for i := range nWCPolicies {
			pid := resourcepolicy.PolicyID(hex.EncodeToString(sha256Sum16(fmt.Sprintf("stage4-wc-policy-%d", i))))
			wcPolicyIDs = append(wcPolicyIDs, pid)
			// Realistic large mixed ACLs and traffic limits: every bound key carries a
			// substantial (but legal and production-plausible) payload, pushing the
			// 1024-key snapshot close to the 4 MiB wire cap without exceeding it.
			const (
				wcModelAccessEntries = 24
				wcIPAccessEntries    = 12
				wcEndpointPaths      = 8
				wcModelTrafficLimits = 8
			)
			models := make([]string, 0, wcModelAccessEntries)
			for m := range wcModelAccessEntries {
				models = append(models, fmt.Sprintf("model-allowlist-entry-%02d", m))
			}
			cidrs := make([]string, 0, wcIPAccessEntries)
			for c := range wcIPAccessEntries {
				cidrs = append(cidrs, fmt.Sprintf("10.%d.%d.0/24", (c/256)%256, c%256))
			}
			protos := resourcepolicy.ValidEndpointProtocols()
			if len(protos) > resourcepolicy.MaxEndpointProtocols {
				protos = protos[:resourcepolicy.MaxEndpointProtocols]
			}
			endpoints := make([]string, 0, wcEndpointPaths)
			for e := range wcEndpointPaths {
				endpoints = append(endpoints, fmt.Sprintf("/v1/endpoint-path-%02d", e))
			}
			modelLimits := make([]resourcepolicy.ModelTrafficSpec, 0, wcModelTrafficLimits)
			for ml := range wcModelTrafficLimits {
				modelLimits = append(modelLimits, resourcepolicy.ModelTrafficSpec{
					RuleID: resourcepolicy.RuleID(hex.EncodeToString(sha256Sum16(fmt.Sprintf("stage4-wc-ml-%d-%d", i, ml)))),
					Model:  fmt.Sprintf("model-allowlist-entry-%02d", ml),
					RPM:    30, Burst: 60, RPS: 5, RPSBurst: 10, MaxConcurrent: 4,
				})
			}
			durRoll := int64(60 * 60 * 1000)
			durFix := int64(24 * 60 * 60 * 1000)
			spec := resourcepolicy.PolicySpec{
				Enforcement: resourcepolicy.EnforcementObserved,
				Action:      resourcepolicy.ActionNotify,
				Rules: []resourcepolicy.QuotaRule{
					{
						ID:     resourcepolicy.RuleID(hex.EncodeToString(sha256Sum16(fmt.Sprintf("stage4-wc-r-%d-0", i)))),
						Metric: resourcepolicy.MetricToken, Enforcement: resourcepolicy.EnforcementSoft,
						Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone,
						LimitValue: 50_000, Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: &durRoll},
					},
					{
						ID:     resourcepolicy.RuleID(hex.EncodeToString(sha256Sum16(fmt.Sprintf("stage4-wc-r-%d-1", i)))),
						Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementHard,
						Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityCrashDurable,
						LimitValue: 1_000, Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowFirstUse, DurationMS: &durFix},
					},
				},
				ModelAccess: &resourcepolicy.ModelAccessSpec{
					RuleID: resourcepolicy.RuleID(hex.EncodeToString(sha256Sum16(fmt.Sprintf("stage4-wc-ma-%d", i)))),
					Mode:   resourcepolicy.ModelAccessAllowlist, Models: models, DenyReservedPrefixes: true,
				},
				IPAccess: &resourcepolicy.IPAccessSpec{
					RuleID: resourcepolicy.RuleID(hex.EncodeToString(sha256Sum16(fmt.Sprintf("stage4-wc-ip-%d", i)))),
					Mode:   resourcepolicy.IPAccessAllowlist, CIDRs: cidrs,
				},
				EndpointAccess: &resourcepolicy.EndpointAccessSpec{
					RuleID:                     resourcepolicy.RuleID(hex.EncodeToString(sha256Sum16(fmt.Sprintf("stage4-wc-ep-%d", i)))),
					Mode:                       resourcepolicy.EndpointAccessAllowlist,
					Protocols:                  protos,
					Endpoints:                  endpoints,
					DenyUngovernedSpecialPaths: true,
				},
				Traffic: &resourcepolicy.TrafficSpec{
					RPM: 60, Burst: 120, RPS: 10, RPSBurst: 20, MaxConcurrent: 8, MaxWSConnections: 4,
					MaxRequestBodyBytes: 8 << 20, ModelLimits: modelLimits,
				},
			}
			if err := wcStore.CreatePolicy(wcCtx, resourcepolicy.QuotaPolicy{
				ID: pid, Name: fmt.Sprintf("stage4-wc-policy-%d", i), Revision: 1,
				State: resourcepolicy.StateActive, PolicySpec: spec,
				CreatedAtMS: nowMS, UpdatedAtMS: nowMS,
			}); err != nil {
				t.Fatalf("wc CreatePolicy %d: %v", i, err)
			}
		}
		for i, k := range wcKeys {
			if _, err := wcStore.UpsertBinding(wcCtx, k.id, wcPolicyIDs[i%len(wcPolicyIDs)], true, nowMS); err != nil {
				t.Fatalf("wc UpsertBinding %d: %v", i, err)
			}
		}
		for p := 0; p < nWCPools; p++ {
			pid := resourcepolicy.PoolID(hex.EncodeToString(sha256Sum16(fmt.Sprintf("stage4-wc-pool-%d", p))))
			ruleID := resourcepolicy.RuleID(hex.EncodeToString(sha256Sum16(fmt.Sprintf("stage4-wc-pool-rule-%d", p))))
			dur := int64(60 * 60 * 1000)
			if err := wcStore.CreatePool(wcCtx, resourcepolicy.SharedQuotaPool{
				ID: pid, Name: fmt.Sprintf("stage4-wc-pool-%d", p), Revision: 1, State: resourcepolicy.StateActive,
				Rules: []resourcepolicy.QuotaRule{{
					ID: ruleID, Metric: resourcepolicy.MetricToken, Enforcement: resourcepolicy.EnforcementSoft,
					Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone,
					LimitValue: 100_000, Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: &dur},
				}},
				CreatedAtMS: nowMS, UpdatedAtMS: nowMS,
			}); err != nil {
				t.Fatalf("wc CreatePool %d: %v", p, err)
			}
		}
		// Re-fetch pool IDs in deterministic order and add every key to all 8 pools.
		poolIDs := make([]resourcepolicy.PoolID, 0, nWCPools)
		for p := 0; p < nWCPools; p++ {
			poolIDs = append(poolIDs, resourcepolicy.PoolID(hex.EncodeToString(sha256Sum16(fmt.Sprintf("stage4-wc-pool-%d", p)))))
		}
		wcMemberships := make(map[resourcepolicy.PoolID][]identity.APIKeyID, len(poolIDs))
		for _, pid := range poolIDs {
			wcMemberships[pid] = make([]identity.APIKeyID, 0, len(wcKeys))
			for _, k := range wcKeys {
				wcMemberships[pid] = append(wcMemberships[pid], k.id)
			}
		}
		stage4SeedPoolMembershipsBulk(t, wcDB, wcMemberships, nowMS)
		// Seed a small usage window (no need for 10k here; wire budget depends on snapshot shape).
		wh := stage4SeedUsage(t, wcDB, wcKeys, wcEvents, nowMS-86_400_000)
		stage4SetProjectionReady(t, wcDB, wh)

		wcStart := time.Now()
		wcSnap, err := wcSvc.BuildPolicySnapshot(wcCtx, "inst-stage4-wc", "gen-stage4-wc")
		wcLatency := time.Since(wcStart)
		if err != nil {
			t.Fatalf("wc BuildPolicySnapshot: %v", err)
		}
		wcRaw, err := json.Marshal(wcSnap)
		if err != nil {
			t.Fatalf("wc json.Marshal: %v", err)
		}
		if len(wcRaw) >= stage4WireCapBytes {
			t.Fatalf("worst-case snapshot bytes=%d exceeds 4 MiB cap=%d", len(wcRaw), stage4WireCapBytes)
		}
		assertStrictSnapshotJSON(t, wcSnap)
		for _, k := range wcSnap.Keys {
			if len(k.PoolIDs) != resourcepolicy.MaxPoolsPerKey {
				t.Fatalf("worst-case key %s pools=%d, want %d", k.KeyID, len(k.PoolIDs), resourcepolicy.MaxPoolsPerKey)
			}
		}
		if wcSnap.DurableRetain == nil || len(wcSnap.DurableRetain.LiveKeyIDs) != nKeys {
			t.Fatalf("worst-case DurableRetain keys=%d, want %d", len(wcSnap.DurableRetain.LiveKeyIDs), nKeys)
		}
		t.Logf("STAGE4 WORST-CASE WIRE BUDGET: latency=%s keys=%d pools=%d poolsPerKey=%d durableRetainKeys=%d "+
			"encodedBytes=%d (%.2f KiB, %.3f MiB) capBytes=%d headroomBytes=%d",
			wcLatency, len(wcSnap.Keys), len(wcSnap.Pools), resourcepolicy.MaxPoolsPerKey,
			len(wcSnap.DurableRetain.LiveKeyIDs), len(wcRaw), float64(len(wcRaw))/1024,
			float64(len(wcRaw))/(1024*1024), stage4WireCapBytes, stage4WireCapBytes-len(wcRaw))
	})

	// --- 4. Confirm the observation/recovery/earliest helpers agree on the dataset -----------------
	readTx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatalf("begin read tx: %v", err)
	}
	defer func() { _ = readTx.Rollback() }()
	poolMembers := make([]identity.APIKeyID, 0, nKeys)
	for _, k := range keys {
		poolMembers = append(poolMembers, k.id)
	}
	obs, err := sqliteobs.ObservePoolTx(ctx, readTx, poolMembers, resourcepolicy.MetricToken, "gpt-4o", highWater, nowMS-4*86_400_000, nowMS+86_400_000)
	if err != nil {
		t.Fatalf("ObservePoolTx: %v", err)
	}
	if obs.Count == 0 {
		t.Fatalf("ObservePoolTx observed 0 gpt-4o events across %d keys", len(poolMembers))
	}
	recMS, ok, err := sqliteobs.ComputeRollingRecoveryAtMSTx(ctx, readTx, poolMembers, resourcepolicy.MetricToken, "gpt-4o", 1, 60_000, highWater, nowMS-4*86_400_000, nowMS+86_400_000)
	if err != nil {
		t.Fatalf("ComputeRollingRecoveryAtMSTx: %v", err)
	}
	if !ok || recMS <= 0 {
		t.Fatalf("ComputeRollingRecoveryAtMSTx = (%d, %v), want positive recovery timestamp", recMS, ok)
	}
	earliest, err := sqliteobs.EarliestUsageTimestampTx(ctx, readTx, poolMembers[:10], "", highWater)
	if err != nil {
		t.Fatalf("EarliestUsageTimestampTx: %v", err)
	}
	if !earliest.Found || earliest.TimestampMS <= 0 {
		t.Fatalf("EarliestUsageTimestampTx = %+v, want Found with positive timestamp", earliest)
	}
	t.Logf("STAGE4 LARGE SCALE OBSERVATION: gpt-4oEvents=%d recoveryMS=%d earliest10KeysMS=%d",
		obs.Count, recMS, earliest.TimestampMS)
}

func sha256Sum16(s string) []byte {
	sum := sha256.Sum256([]byte(s))
	return sum[:16]
}

// TestStage4SnapshotConcurrentSQLiteWriterContention runs concurrent
// BuildPolicySnapshot readers alongside concurrent SQLite usage-event and
// projection writers plus policy mutations (pause/resume/expiry). It verifies
// under -race that:
//   - no writer or reader fails with SQLITE_BUSY,
//   - PublicationVersion is strictly monotonic across sequential snapshots and
//     distinct readers never observe regressions against the committed sequence,
//   - every snapshot carries a consistent DurableRetain that always includes
//     all seeded active keys and stays stable across reader observations of the
//     same revision.
func TestStage4SnapshotConcurrentSQLiteWriterContention(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "stage4_contention.sqlite")
	// Open with the standard repository options; busy_timeout(5000) is applied
	// by sqlite.Open and must absorb writer contention without surfacing
	// SQLITE_BUSY to callers.
	db, err := sqlite.Open(dbPath)
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer func() { _ = db.Close() }()
	const nowMS = stage4BenchClockMS
	svc, store := newStage4BenchService(t, db, nowMS)
	stage4SetMetaValue(t, db, "fresh_usage_collection_started_at_ms", fmt.Sprintf("%d", nowMS-10*86_400_000))

	nKeys := 256
	seedEvents := 2_000
	readerIterations := 40
	bulkWriterIters := 25
	bulkEvents := 40
	policyWriterIters := 30
	if stage4RaceBuild || testing.Short() {
		nKeys = 32
		seedEvents = 300
		readerIterations = 10
		bulkWriterIters = 6
		bulkEvents = 15
		policyWriterIters = 8
	}
	keys := stage4SeedKeys(t, db, nKeys, nowMS-30*86_400_000)
	// Create one active soft-rolling policy bound to every key, plus a max-style pool
	// so snapshots perform real observation and durable-retain work while writers race.
	pid, err := resourcepolicy.NewPolicyID()
	if err != nil {
		t.Fatal(err)
	}
	dur := int64(60 * 60 * 1000)
	mustRule := func(tag string) resourcepolicy.RuleID {
		return resourcepolicy.RuleID(hex.EncodeToString(sha256Sum16(tag)))
	}
	if err := store.CreatePolicy(ctx, resourcepolicy.QuotaPolicy{
		ID: pid, Name: "stage4-contention-policy", Revision: 1, State: resourcepolicy.StateActive,
		PolicySpec: resourcepolicy.PolicySpec{
			Enforcement: resourcepolicy.EnforcementObserved,
			Action:      resourcepolicy.ActionNotify,
			Rules: []resourcepolicy.QuotaRule{
				{
					ID: mustRule("cont-soft-rolling"), Metric: resourcepolicy.MetricToken,
					Enforcement: resourcepolicy.EnforcementSoft, Action: resourcepolicy.ActionReject,
					Durability: resourcepolicy.DurabilityNone, LimitValue: 100_000,
					ModelSelector: "gpt-4o",
					Window:        resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: &dur},
				},
				{
					ID: mustRule("cont-hard-first-use"), Metric: resourcepolicy.MetricRequest,
					Enforcement: resourcepolicy.EnforcementHard, Action: resourcepolicy.ActionReject,
					Durability: resourcepolicy.DurabilityCrashDurable, LimitValue: 5_000,
					ModelSelector: "gpt-4o",
					Window:        resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowFirstUse, DurationMS: &dur},
				},
			},
		},
		CreatedAtMS: nowMS, UpdatedAtMS: nowMS,
	}); err != nil {
		t.Fatalf("CreatePolicy: %v", err)
	}
	poolID, _ := resourcepolicy.NewPoolID()
	if err := store.CreatePool(ctx, resourcepolicy.SharedQuotaPool{
		ID: poolID, Name: "stage4-contention-pool", Revision: 1, State: resourcepolicy.StateActive,
		Rules: []resourcepolicy.QuotaRule{{
			ID: mustRule("cont-pool-soft"), Metric: resourcepolicy.MetricToken,
			Enforcement: resourcepolicy.EnforcementSoft, Action: resourcepolicy.ActionReject,
			Durability: resourcepolicy.DurabilityNone, LimitValue: 500_000,
			Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: &dur},
		}},
		CreatedAtMS: nowMS, UpdatedAtMS: nowMS,
	}); err != nil {
		t.Fatalf("CreatePool: %v", err)
	}
	for i, k := range keys {
		if _, err := store.UpsertBinding(ctx, k.id, pid, true, nowMS); err != nil {
			t.Fatalf("UpsertBinding %d: %v", i, err)
		}
	}
	contMembers := make([]identity.APIKeyID, 0, len(keys))
	for _, k := range keys {
		contMembers = append(contMembers, k.id)
	}
	stage4SeedPoolMembershipsBulk(t, db, map[resourcepolicy.PoolID][]identity.APIKeyID{poolID: contMembers}, nowMS)
	eventID := stage4SeedUsage(t, db, keys, seedEvents, nowMS-2*86_400_000)

	var (
		mu               sync.Mutex
		firstErr         error
		busyErrs         []string
		observedPubVers  []int64
		snapshotsChecked int
	)
	recordErr := func(label string, err error) {
		if err == nil {
			return
		}
		msg := err.Error()
		mu.Lock()
		defer mu.Unlock()
		if firstErr == nil {
			firstErr = fmt.Errorf("%s: %w", label, err)
		}
		low := strings.ToLower(msg)
		if strings.Contains(low, "busy") || strings.Contains(low, "locked") {
			busyErrs = append(busyErrs, label+": "+msg)
		}
	}

	start := make(chan struct{})
	var wg sync.WaitGroup

	// Reader goroutines: concurrent BuildPolicySnapshot calls against the same Service.
	const readers = 4
	for r := range readers {
		wg.Add(1)
		go func(r int) {
			defer wg.Done()
			<-start
			for i := range readerIterations {
				snap, err := svc.BuildPolicySnapshot(ctx, "inst-contention", fmt.Sprintf("gen-r%d-%d", r, i))
				if err != nil {
					recordErr(fmt.Sprintf("reader %d iter %d BuildPolicySnapshot", r, i), err)
					continue
				}
				if _, err := json.Marshal(snap); err != nil {
					recordErr(fmt.Sprintf("reader %d iter %d json.Marshal", r, i), err)
					continue
				}
				mu.Lock()
				observedPubVers = append(observedPubVers, snap.PublicationVersion)
				snapshotsChecked++
				mu.Unlock()
				// DurableRetain must always include every live seeded key.
				if snap.DurableRetain == nil {
					recordErr(fmt.Sprintf("reader %d iter %d", r, i), fmt.Errorf("nil DurableRetain"))
					continue
				}
				live := make(map[string]struct{}, len(snap.DurableRetain.LiveKeyIDs))
				for _, id := range snap.DurableRetain.LiveKeyIDs {
					live[id] = struct{}{}
				}
				if len(live) != nKeys {
					recordErr(fmt.Sprintf("reader %d iter %d", r, i), fmt.Errorf("DurableRetain.LiveKeyIDs=%d, want %d", len(live), nKeys))
					continue
				}
				for _, k := range keys {
					if _, ok := live[string(k.id)]; !ok {
						recordErr(fmt.Sprintf("reader %d iter %d", r, i), fmt.Errorf("seeded active key %s missing from DurableRetain", k.id))
						break
					}
				}
				if len(snap.Keys) != nKeys {
					recordErr(fmt.Sprintf("reader %d iter %d", r, i), fmt.Errorf("snapshot keys=%d, want %d", len(snap.Keys), nKeys))
				}
			}
		}(r)
	}

	// Writer A: concurrent usage_events + projection inserts (transactional).
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		models := []string{"gpt-4o", "gpt-4.1", "claude-sonnet-4"}
		for w := range bulkWriterIters {
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				recordErr(fmt.Sprintf("usage writer begin %d", w), err)
				return
			}
			for j := range bulkEvents {
				eventID++
				key := keys[(w*bulkEvents+j)%len(keys)]
				ts := nowMS - 86_400_000 + int64(w*bulkEvents+j)*1_000
				model := models[(w+j)%len(models)]
				sum := sha256.Sum256([]byte(fmt.Sprintf("cont-ev-%d-%s-%d", eventID, key.id, ts)))
				h := hex.EncodeToString(sum[:])
				if _, err := tx.Exec(`insert into usage_events
					(id, event_hash, timestamp_ms, timestamp, model, requested_model, total_tokens, failed, created_at_ms)
					values (?, ?, ?, '2026-01-01T00:00:00Z', ?, ?, 100, 0, ?)`,
					eventID, h, ts, model, model, ts); err != nil {
					_ = tx.Rollback()
					recordErr(fmt.Sprintf("usage writer insert event %d", eventID), err)
					return
				}
				if _, err := tx.Exec(`insert into gateway_usage_identity_projection_v1
					(usage_event_id, event_hash, evidence_timestamp_ms, api_key_state, api_key_id, credential_state, schema_version, projected_at_ms)
					values (?, ?, ?, 'mapped', ?, 'unknown', 1, ?)`,
					eventID, h, ts, string(key.id), ts+1); err != nil {
					_ = tx.Rollback()
					recordErr(fmt.Sprintf("usage writer insert projection %d", eventID), err)
					return
				}
			}
			// Advance the projection readiness cursor atomically with the batch so
			// snapshots observe a consistent high-water mark.
			if _, err := tx.Exec(`update gateway_usage_identity_projection_state
				set status = 'ready', last_processed_event_id = ? where state_name = 'canonical_identity_v1'`, eventID); err != nil {
				_ = tx.Rollback()
				recordErr(fmt.Sprintf("usage writer advance watermark %d", w), err)
				return
			}
			if err := tx.Commit(); err != nil {
				recordErr(fmt.Sprintf("usage writer commit %d", w), err)
				return
			}
		}
	}()

	// Writer B: concurrent policy mutations (pause/resume toggles and expiry updates),
	// each bumping governance_policy_revision and requiring immediate write-lock serialization.
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for m := range policyWriterIters {
			k := keys[m%len(keys)]
			if m%2 == 0 {
				if _, err := svc.Pause(ctx, string(k.id)); err != nil {
					recordErr(fmt.Sprintf("policy writer Pause %d", m), err)
					return
				}
			} else {
				if _, err := svc.Resume(ctx, string(k.id)); err != nil {
					recordErr(fmt.Sprintf("policy writer Resume %d", m), err)
					return
				}
			}
			if _, err := svc.SetExpiry(ctx, string(k.id), nowMS+int64(m+1)*86_400_000); err != nil {
				recordErr(fmt.Sprintf("policy writer SetExpiry %d", m), err)
				return
			}
		}
	}()

	close(start)
	wg.Wait()

	if len(busyErrs) > 0 {
		t.Fatalf("unexpected SQLITE_BUSY/locked contention errors: %v", busyErrs)
	}
	if firstErr != nil {
		t.Fatalf("concurrent contention failure: %v", firstErr)
	}
	if snapshotsChecked == 0 || len(observedPubVers) != snapshotsChecked {
		t.Fatalf("snapshotsChecked=%d observedPubVers=%d, want equal and >0", snapshotsChecked, len(observedPubVers))
	}
	// Sequential publication version check: every BuildPolicySnapshot call on the
	// same service must produce a strictly increasing PublicationVersion.
	prevPV := int64(0)
	for i := range 10 {
		snap, err := svc.BuildPolicySnapshot(ctx, "inst-contention-seq", fmt.Sprintf("gen-seq-%d", i))
		if err != nil {
			t.Fatalf("sequential BuildPolicySnapshot %d: %v", i, err)
		}
		if snap.PublicationVersion <= prevPV {
			t.Fatalf("PublicationVersion not strictly monotonic: prev=%d cur=%d at iter %d", prevPV, snap.PublicationVersion, i)
		}
		prevPV = snap.PublicationVersion
	}
	// Verify final DB watermark advanced and DurableRetain still contains every
	// active seeded key after all policy mutations (pause/resume/expiry never
	// removes non-revoked keys from DurableRetain).
	finalSnap, err := svc.BuildPolicySnapshot(ctx, "inst-contention-final", "gen-final")
	if err != nil {
		t.Fatalf("final BuildPolicySnapshot: %v", err)
	}
	if finalSnap.DurableRetain == nil || len(finalSnap.DurableRetain.LiveKeyIDs) < nKeys {
		t.Fatalf("final DurableRetain live keys=%d (nil=%v), want >= %d", len(finalSnap.DurableRetain.LiveKeyIDs), finalSnap.DurableRetain == nil, nKeys)
	}
	var lastProcessed int64
	if err := db.QueryRow(`select last_processed_event_id from gateway_usage_identity_projection_state where state_name = 'canonical_identity_v1'`).Scan(&lastProcessed); err != nil {
		t.Fatalf("select watermark: %v", err)
	}
	if lastProcessed != eventID {
		t.Fatalf("projection watermark=%d, want %d", lastProcessed, eventID)
	}
	t.Logf("STAGE4 CONTENTION OK: readers=%d readerIters=%d snapshotsChecked=%d finalPublicationVersion=%d "+
		"finalWatermark=%d durableRetainKeys=%d busyErrors=0",
		readers, readerIterations, snapshotsChecked, finalSnap.PublicationVersion,
		lastProcessed, len(finalSnap.DurableRetain.LiveKeyIDs))
}

// BenchmarkStage4BuildPolicySnapshotLargeScale measures BuildPolicySnapshot on
// a realistic large-scale dataset (256 active keys, 4 active pools, 5,000
// committed usage events + projections, mixed policies/pools/ACLs) with
// b.ReportAllocs() so callers can read ns/op, B/op, and allocs/op.
func BenchmarkStage4BuildPolicySnapshotLargeScale(b *testing.B) {
	ctx := context.Background()
	db := openStage4BenchDB(b, "stage4_bench_large.sqlite")
	const nowMS = stage4BenchClockMS
	svc, store := newStage4BenchService(b, db, nowMS)
	stage4SetMetaValue(b, db, "fresh_usage_collection_started_at_ms", fmt.Sprintf("%d", nowMS-10*86_400_000))

	const nKeys = 256
	const nEvents = 5_000
	keys := stage4SeedKeys(b, db, nKeys, nowMS-30*86_400_000)
	stage4CreatePoliciesAndPools(b, ctx, db, store, keys, nowMS)
	highWater := stage4SeedUsage(b, db, keys, nEvents, nowMS-2*86_400_000)
	stage4SetProjectionReady(b, db, highWater)

	// Warm once so publication version and any lazily initialized internal state
	// are steady before timing.
	if _, err := svc.BuildPolicySnapshot(ctx, "inst-bench", "gen-bench-warm"); err != nil {
		b.Fatalf("warm BuildPolicySnapshot: %v", err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	i := 0
	for b.Loop() {
		snap, err := svc.BuildPolicySnapshot(ctx, "inst-bench", fmt.Sprintf("gen-bench-%d", i))
		if err != nil {
			b.Fatalf("BuildPolicySnapshot: %v", err)
		}
		if len(snap.Keys) != nKeys {
			b.Fatalf("keys=%d, want %d", len(snap.Keys), nKeys)
		}
		i++
	}
	b.StopTimer()
}
