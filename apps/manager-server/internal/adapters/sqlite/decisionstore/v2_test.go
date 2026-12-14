package decisionstore_test

import (
	"errors"
	"sync"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/gatewaydecision"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	ports "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/ports/decisionstore"
)

func TestDecisionStoreV2AppendListRecentAndNotificationDedupe(t *testing.T) {
	db, store := open(t)
	keyID := event().APIKeyID

	ruleA, _ := resourcepolicy.NewRuleID()
	ruleB, _ := resourcepolicy.NewRuleID()

	ev1 := event()
	ev1.EvaluatedAtMS = 1000
	firstV1, inserted, err := store.Append(ctx, ev1)
	if err != nil || !inserted {
		t.Fatalf("append v1: inserted=%v err=%v", inserted, err)
	}

	ev2A := event()
	ev2A.DecisionID, _ = gatewaydecision.NewDecisionID()
	ev2A.SchemaVersion = gatewaydecision.SchemaVersionV2
	ev2A.RuleID = ruleA
	ev2A.DedupeKey = gatewaydecision.DedupeKey("1111111111111111111111111111111111111111111111111111111111111111")
	ev2A.EvaluatedAtMS = 2000
	firstV2A, inserted, err := store.Append(ctx, ev2A)
	if err != nil || !inserted {
		t.Fatalf("append v2A: inserted=%v err=%v", inserted, err)
	}

	// Idempotent replay of v2 event returns first persisted DecisionID.
	replay := ev2A
	replay.DecisionID, _ = gatewaydecision.NewDecisionID()
	replay.EvaluatedAtMS = 2500
	replayed, inserted, err := store.Append(ctx, replay)
	if err != nil || inserted || replayed.DecisionID != firstV2A.DecisionID {
		t.Fatalf("replay v2A = %+v, inserted=%v, err=%v; want original ID %s", replayed, inserted, err, firstV2A.DecisionID)
	}

	// Semantic mismatch with same dedupe key fails closed with ErrDedupeConflict.
	conflict := ev2A
	conflict.DecisionID, _ = gatewaydecision.NewDecisionID()
	conflict.RuleID = ruleB
	if _, _, err := store.Append(ctx, conflict); !errors.Is(err, ports.ErrDedupeConflict) {
		t.Fatalf("conflict append err = %v, want ErrDedupeConflict", err)
	}

	// LoadByID finds both v1 and v2.
	loadedV1, err := store.LoadByID(ctx, firstV1.DecisionID)
	if err != nil || loadedV1.SchemaVersion != 1 {
		t.Fatalf("LoadByID v1 = %+v, %v", loadedV1, err)
	}
	loadedV2, err := store.LoadByID(ctx, firstV2A.DecisionID)
	if err != nil || loadedV2.SchemaVersion != 2 || loadedV2.RuleID != ruleA {
		t.Fatalf("LoadByID v2 = %+v, %v", loadedV2, err)
	}

	// ListRecentByAPIKey merges v1 + v2 newest-first.
	recent, err := store.ListRecentByAPIKey(ctx, keyID, 10)
	if err != nil || len(recent) != 2 {
		t.Fatalf("ListRecentByAPIKey = %d, %v; want 2", len(recent), err)
	}
	if recent[0].DecisionID != firstV2A.DecisionID || recent[1].DecisionID != firstV1.DecisionID {
		t.Fatalf("recent ordering = [%s, %s], want [%s, %s]", recent[0].DecisionID, recent[1].DecisionID, firstV2A.DecisionID, firstV1.DecisionID)
	}

	// Concurrent fixed-window notification dedupe: exactly one goroutine wins the claim.
	deduper, ok := store.(ports.NotificationDedupeStore)
	if !ok {
		t.Fatal("sqlite decisionstore must implement ports.NotificationDedupeStore")
	}
	type claimResult struct {
		claim   ports.NotificationClaim
		claimed bool
	}
	var wg sync.WaitGroup
	results := make(chan claimResult, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			claim, claimed, claimErr := deduper.ClaimNotification(ctx, keyID, ruleA, resourcepolicy.WindowFixed, 1000, 5000, 1, 2000)
			if claimErr != nil {
				t.Errorf("ClaimNotification: %v", claimErr)
				return
			}
			results <- claimResult{claim: claim, claimed: claimed}
		}()
	}
	wg.Wait()
	close(results)
	winCount := 0
	var winningClaim ports.NotificationClaim
	for r := range results {
		if r.claimed {
			winCount++
			winningClaim = r.claim
		}
	}
	if winCount != 1 {
		t.Fatalf("concurrent ClaimNotification winners = %d, want 1", winCount)
	}

	// Release allows re-claim.
	if err := deduper.ReleaseNotification(ctx, winningClaim); err != nil {
		t.Fatalf("ReleaseNotification: %v", err)
	}
	reclaim, reclaimed, err := deduper.ClaimNotification(ctx, keyID, ruleA, resourcepolicy.WindowFixed, 1000, 5000, 1, 2100)
	if err != nil || !reclaimed || reclaim.WindowEndMS != 5000 {
		t.Fatalf("re-claim after release = (%+v, %v, %v); want true", reclaim, reclaimed, err)
	}

	// Rolling-window notification dedupe: concurrent claims allow only 1 winner,
	// overlapping windows are suppressed, roll-off replaces in place (bounded 1 row),
	// and ReleaseNotification restores the previous rolling cycle on failure.
	var rollWG sync.WaitGroup
	rollResults := make(chan claimResult, 8)
	for i := range 8 {
		rollWG.Add(1)
		go func(offset int64) {
			defer rollWG.Done()
			claim, claimed, claimErr := deduper.ClaimNotification(ctx, keyID, ruleB, resourcepolicy.WindowRolling, 1000+offset*10, 6000+offset*10, 1, 6000+offset)
			if claimErr != nil {
				t.Errorf("rolling ClaimNotification: %v", claimErr)
				return
			}
			rollResults <- claimResult{claim: claim, claimed: claimed}
		}(int64(i))
	}
	rollWG.Wait()
	close(rollResults)
	rollWins := 0
	var firstRollClaim ports.NotificationClaim
	for r := range rollResults {
		if r.claimed {
			rollWins++
			firstRollClaim = r.claim
		}
	}
	if rollWins != 1 {
		t.Fatalf("concurrent rolling winners = %d, want 1", rollWins)
	}
	countRollingRows := func() int {
		t.Helper()
		var n int
		if err := db.QueryRowContext(ctx, `select count(*) from gateway_quota_notification_dedupe where api_key_id = ? and rule_id = ? and policy_revision = 1`, keyID, ruleB).Scan(&n); err != nil {
			t.Fatalf("count rolling rows: %v", err)
		}
		return n
	}
	if got := countRollingRows(); got != 1 {
		t.Fatalf("rolling dedupe rows after first cycle = %d, want 1", got)
	}
	// Overlapping rolling window (start < existing end) must be suppressed.
	if _, claimed, err := deduper.ClaimNotification(ctx, keyID, ruleB, resourcepolicy.WindowRolling, firstRollClaim.WindowEndMS-1, firstRollClaim.WindowEndMS+4999, 1, 7000); err != nil || claimed {
		t.Fatalf("overlapping rolling claim = (%v, %v), want false", claimed, err)
	}
	// Rolled-off window (start >= existing end) claims and replaces row in place.
	secondClaim, claimed, err := deduper.ClaimNotification(ctx, keyID, ruleB, resourcepolicy.WindowRolling, firstRollClaim.WindowEndMS, firstRollClaim.WindowEndMS+5000, 1, 12000)
	if err != nil || !claimed || !secondClaim.HadPrevious {
		t.Fatalf("rolled-off claim = (%+v, %v, %v), want claimed with HadPrevious=true", secondClaim, claimed, err)
	}
	if got := countRollingRows(); got != 1 {
		t.Fatalf("rolling dedupe rows after replacement = %d, want 1", got)
	}
	// Delivery failure rollback restores the first rolling cycle row.
	if err := deduper.ReleaseNotification(ctx, secondClaim); err != nil {
		t.Fatalf("ReleaseNotification rolling replacement: %v", err)
	}
	if got := countRollingRows(); got != 1 {
		t.Fatalf("rolling dedupe rows after release restore = %d, want 1", got)
	}
	// Earlier overlapping cycle remains suppressed, while rolled-off cycle can retry.
	if _, claimed, err := deduper.ClaimNotification(ctx, keyID, ruleB, resourcepolicy.WindowRolling, firstRollClaim.WindowEndMS-1, firstRollClaim.WindowEndMS+4999, 1, 12100); err != nil || claimed {
		t.Fatalf("restored predecessor must still suppress cycle 1: claimed=%v err=%v", claimed, err)
	}
	if _, claimed, err := deduper.ClaimNotification(ctx, keyID, ruleB, resourcepolicy.WindowRolling, firstRollClaim.WindowEndMS, firstRollClaim.WindowEndMS+5000, 1, 12200); err != nil || !claimed {
		t.Fatalf("retry of rolled-off cycle after release = (%v, %v), want true", claimed, err)
	}
	if got := countRollingRows(); got != 1 {
		t.Fatalf("rolling dedupe rows after retry = %d, want 1", got)
	}
}
