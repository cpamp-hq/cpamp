package freshkeys

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/adapters/sqlite/policystore"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	repo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/freshkeys"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/security"
)

func seedOrderingMetaAndProjection(t *testing.T, db *sql.DB, collectionStartedAtMS int64) {
	t.Helper()
	if _, err := db.Exec(
		`insert into settings (key, value, updated_at_ms) values ('fresh_usage_collection_started_at_ms', ?, 1)
		 on conflict(key) do update set value = excluded.value, updated_at_ms = excluded.updated_at_ms`,
		fmt.Sprintf("%d", collectionStartedAtMS),
	); err != nil {
		t.Fatalf("set fresh_usage_collection_started_at_ms: %v", err)
	}
	if _, err := db.Exec(
		`update gateway_usage_identity_projection_state
		 set status = 'ready', last_processed_event_id = 0
		 where state_name = 'canonical_identity_v1'`,
	); err != nil {
		t.Fatalf("set projection ready: %v", err)
	}
}

func seedOrderingUsageEvent(t *testing.T, db *sql.DB, id int64, keyID identity.APIKeyID, tsMS int64, model string, tokens int64) {
	t.Helper()
	sum := sha256.Sum256([]byte(fmt.Sprintf("r1394-13-ev-%d-%s-%d", id, keyID, tsMS)))
	evHash := hex.EncodeToString(sum[:])
	if _, err := db.Exec(
		`insert into usage_events (id, event_hash, timestamp_ms, timestamp, model, requested_model, total_tokens, failed, created_at_ms)
		 values (?, ?, ?, '2026-12-15T00:00:00Z', ?, ?, ?, 0, ?)`,
		id, evHash, tsMS, model, model, tokens, tsMS,
	); err != nil {
		t.Fatalf("insert usage_events: %v", err)
	}
	if _, err := db.Exec(
		`insert into gateway_usage_identity_projection_v1
		 (usage_event_id, event_hash, evidence_timestamp_ms, api_key_state, api_key_id, credential_state, schema_version, projected_at_ms)
		 values (?, ?, ?, 'mapped', ?, 'unknown', 1, ?)`,
		id, evHash, tsMS, string(keyID), tsMS+1,
	); err != nil {
		t.Fatalf("insert gateway_usage_identity_projection_v1: %v", err)
	}
	if _, err := db.Exec(
		`update gateway_usage_identity_projection_state
		 set status = 'ready', last_processed_event_id = ?
		 where state_name = 'canonical_identity_v1'`,
		id,
	); err != nil {
		t.Fatalf("advance projection watermark: %v", err)
	}
}

func findOrderingSnapshotKey(t *testing.T, snap PolicySnapshot, keyID string) PolicySnapshotKey {
	t.Helper()
	for _, k := range snap.Keys {
		if k.KeyID == keyID {
			return k
		}
	}
	t.Fatalf("key %s not found in PolicySnapshot (%d keys)", keyID, len(snap.Keys))
	return PolicySnapshotKey{}
}

func TestR139413SameMillisecondConcurrentOutOfOrderSnapshotPublication(t *testing.T) {
	t.Parallel()

	type transitionScenario struct {
		name      string
		wantState string
		mutate    func(t *testing.T, db *sql.DB, keyID identity.APIKeyID, nowMS int64, setProbe func(UsageFreshnessSnapshot))
	}

	scenarios := []transitionScenario{
		{
			name:      "AllowedToBlockedSameMillisecond",
			wantState: "blocked",
			mutate: func(t *testing.T, db *sql.DB, keyID identity.APIKeyID, nowMS int64, _ func(UsageFreshnessSnapshot)) {
				t.Helper()
				seedOrderingUsageEvent(t, db, 1, keyID, nowMS-1_000, "gpt-4o", 1_500)
			},
		},
		{
			name:      "AllowedToCoverageBlockedSameMillisecond",
			wantState: "coverage_blocked",
			mutate: func(t *testing.T, _ *sql.DB, _ identity.APIKeyID, nowMS int64, setProbe func(UsageFreshnessSnapshot)) {
				t.Helper()
				setProbe(UsageFreshnessSnapshot{
					Present:              true,
					Phase:                "running",
					PendingItems:         0,
					LastSuccessfulPollAt: nowMS - 120_000,
					MaxFreshnessLagMS:    60_000,
				})
			},
		},
	}

	for _, sc := range scenarios {
		sc := sc
		t.Run(sc.name, func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()
			dbPath := filepath.Join(t.TempDir(), "ordering.sqlite")
			db, err := sqlite.Open(dbPath)
			if err != nil {
				t.Fatalf("sqlite.Open: %v", err)
			}
			defer func() { _ = db.Close() }()
			if err := sqlite.Migrate(db); err != nil {
				t.Fatalf("sqlite.Migrate: %v", err)
			}

			const fixedNowMS int64 = 1_760_000_000_000
			protector, err := security.NewProtector([]byte("r1394-13-ordering-key-32-bytes!!"))
			if err != nil {
				t.Fatalf("NewProtector: %v", err)
			}

			var probeMu sync.RWMutex
			probeState := UsageFreshnessSnapshot{
				Present:              true,
				Phase:                "running",
				PendingItems:         0,
				LastSuccessfulPollAt: fixedNowMS,
				MaxFreshnessLagMS:    60_000,
			}
			setProbe := func(next UsageFreshnessSnapshot) {
				probeMu.Lock()
				probeState = next
				probeMu.Unlock()
			}
			readProbe := func(context.Context) UsageFreshnessSnapshot {
				probeMu.RLock()
				snap := probeState
				probeMu.RUnlock()
				return snap
			}

			var clockMS atomic.Int64
			clockMS.Store(fixedNowMS)

			svc := New(
				repo.New(db),
				protector,
				WithClock(clockMS.Load),
				WithFreshnessProbe(readProbe),
			)
			seedOrderingMetaAndProjection(t, db, fixedNowMS-1_000_000)

			reqID, err := identity.NewAPIKeyID()
			if err != nil {
				t.Fatalf("NewAPIKeyID: %v", err)
			}
			created, _, err := svc.CreateNamed(ctx, string(reqID), "Ordering Key")
			if err != nil {
				t.Fatalf("CreateNamed: %v", err)
			}

			policies := policystore.New(db)
			polID, err := resourcepolicy.ParsePolicyID("33333333333333333333333333333333")
			if err != nil {
				t.Fatalf("ParsePolicyID: %v", err)
			}
			softRuleID := resourcepolicy.RuleID("dddd0000000000000000000000000001")
			dur60s := int64(60_000)
			if err := policies.CreatePolicy(ctx, resourcepolicy.QuotaPolicy{
				ID:       polID,
				Name:     "r1394-13-soft-policy",
				Revision: 1,
				State:    resourcepolicy.StateActive,
				PolicySpec: resourcepolicy.PolicySpec{
					Enforcement: resourcepolicy.EnforcementObserved,
					Action:      resourcepolicy.ActionNotify,
					Rules: []resourcepolicy.QuotaRule{{
						ID:            softRuleID,
						Metric:        resourcepolicy.MetricToken,
						Enforcement:   resourcepolicy.EnforcementSoft,
						Action:        resourcepolicy.ActionReject,
						Durability:    resourcepolicy.DurabilityNone,
						LimitValue:    1_000,
						ModelSelector: "gpt-4o",
						Window: resourcepolicy.WindowSpec{
							Kind:       resourcepolicy.WindowRolling,
							DurationMS: &dur60s,
						},
					}},
				},
				CreatedAtMS: fixedNowMS,
				UpdatedAtMS: fixedNowMS,
			}); err != nil {
				t.Fatalf("CreatePolicy: %v", err)
			}
			if _, err := policies.UpsertBinding(ctx, created.Key.ID, polID, true, fixedNowMS); err != nil {
				t.Fatalf("UpsertBinding: %v", err)
			}

			obsAEntered := make(chan struct{})
			releaseA := make(chan struct{})
			var obsHooked atomic.Bool
			var observedPubVerA atomic.Int64
			svc.afterSnapshotObservation = func(pubVersion, revision int64) {
				if obsHooked.CompareAndSwap(false, true) {
					observedPubVerA.Store(pubVersion)
					close(obsAEntered)
					<-releaseA
				}
			}

			type buildOut struct {
				snap PolicySnapshot
				err  error
			}
			doneA := make(chan buildOut, 1)
			doneB := make(chan buildOut, 1)
			completionOrder := make(chan string, 2)

			go func() {
				snap, buildErr := svc.BuildPolicySnapshot(ctx, "inst-r1394-13", "gen-1")
				completionOrder <- "A"
				doneA <- buildOut{snap: snap, err: buildErr}
			}()

			select {
			case <-obsAEntered:
			case <-time.After(5 * time.Second):
				close(releaseA)
				t.Fatal("timed out waiting for build A afterSnapshotObservation")
			}

			// Mutate state while fixedNowMS stays identical and build A is paused after observation.
			sc.mutate(t, db, created.Key.ID, fixedNowMS, setProbe)

			go func() {
				snap, buildErr := svc.BuildPolicySnapshot(ctx, "inst-r1394-13", "gen-1")
				completionOrder <- "B"
				doneB <- buildOut{snap: snap, err: buildErr}
			}()

			var resB buildOut
			select {
			case resB = <-doneB:
			case <-time.After(5 * time.Second):
				close(releaseA)
				t.Fatal("timed out waiting for build B to complete ahead of stalled build A (lock held across hook?)")
			}
			if resB.err != nil {
				close(releaseA)
				t.Fatalf("build B failed: %v", resB.err)
			}

			// Release build A only AFTER build B has completed.
			close(releaseA)

			var resA buildOut
			select {
			case resA = <-doneA:
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for build A to complete")
			}
			if resA.err != nil {
				t.Fatalf("build A failed: %v", resA.err)
			}

			first := <-completionOrder
			second := <-completionOrder
			if first != "B" || second != "A" {
				t.Fatalf("completion order = (%s, %s), want (B, A)", first, second)
			}

			snapA := resA.snap
			snapB := resB.snap
			if snapA.GeneratedAtMS != fixedNowMS || snapB.GeneratedAtMS != fixedNowMS {
				t.Fatalf("GeneratedAtMS = (A=%d, B=%d), want both %d", snapA.GeneratedAtMS, snapB.GeneratedAtMS, fixedNowMS)
			}
			if snapA.Revision != snapB.Revision {
				t.Fatalf("Revision mismatch: A=%d, B=%d", snapA.Revision, snapB.Revision)
			}
			if snapA.PublicationVersion != observedPubVerA.Load() {
				t.Fatalf("snapA.PublicationVersion = %d, want observed %d", snapA.PublicationVersion, observedPubVerA.Load())
			}
			if snapA.PublicationVersion >= snapB.PublicationVersion {
				t.Fatalf("out-of-order hazard: snapA.PublicationVersion=%d >= snapB.PublicationVersion=%d", snapA.PublicationVersion, snapB.PublicationVersion)
			}

			keyA := findOrderingSnapshotKey(t, snapA, string(created.Key.ID))
			if keyA.SoftQuota != nil && len(keyA.SoftQuota.Holds) != 0 {
				t.Fatalf("snapA expected 0 holds (allowed), got %+v", keyA.SoftQuota)
			}

			keyB := findOrderingSnapshotKey(t, snapB, string(created.Key.ID))
			if keyB.SoftQuota == nil || len(keyB.SoftQuota.Holds) != 1 || keyB.SoftQuota.Holds[0].State != sc.wantState {
				t.Fatalf("snapB expected 1 %q hold, got %+v", sc.wantState, keyB.SoftQuota)
			}

			// Verify Manager restart against the same SQLite DB with a backward wall-clock jump
			// continues emitting strictly higher PublicationVersion.
			const backwardNowMS int64 = fixedNowMS - 260_000_000
			svcRestarted := New(
				repo.New(db),
				protector,
				WithClock(func() int64 { return backwardNowMS }),
				WithFreshnessProbe(func(context.Context) UsageFreshnessSnapshot {
					return UsageFreshnessSnapshot{
						Present:              true,
						Phase:                "running",
						LastSuccessfulPollAt: backwardNowMS,
						MaxFreshnessLagMS:    60_000,
					}
				}),
			)
			snapRestarted, err := svcRestarted.BuildPolicySnapshot(ctx, "inst-r1394-13", "gen-2")
			if err != nil {
				t.Fatalf("restarted BuildPolicySnapshot failed: %v", err)
			}
			if snapRestarted.PublicationVersion <= snapB.PublicationVersion {
				t.Fatalf("post-restart PublicationVersion=%d <= snapB.PublicationVersion=%d under backward clock",
					snapRestarted.PublicationVersion, snapB.PublicationVersion)
			}
			snapRestarted2, err := svcRestarted.BuildPolicySnapshot(ctx, "inst-r1394-13", "gen-2")
			if err != nil {
				t.Fatalf("restarted second BuildPolicySnapshot failed: %v", err)
			}
			if snapRestarted2.PublicationVersion <= snapRestarted.PublicationVersion {
				t.Fatalf("post-restart second PublicationVersion=%d <= first=%d",
					snapRestarted2.PublicationVersion, snapRestarted.PublicationVersion)
			}
		})
	}
}
