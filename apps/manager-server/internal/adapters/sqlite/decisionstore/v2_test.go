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
	policyA := ev1.PolicyID
	policyB, _ := resourcepolicy.NewPolicyID()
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
			claim, claimed, claimErr := deduper.ClaimNotification(ctx, keyID, policyA, ruleA, resourcepolicy.WindowFixed, 1000, 5000, 1, 2000)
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

	// P1-03: Policy B sharing the exact same RuleID + Revision + Window on the same key
	// must NOT be suppressed by Policy A's claim.
	claimB, claimedB, err := deduper.ClaimNotification(ctx, keyID, policyB, ruleA, resourcepolicy.WindowFixed, 1000, 5000, 1, 2000)
	if err != nil || !claimedB || claimB.PolicyID != policyB {
		t.Fatalf("cross-policy fixed claimB = (%+v, %v, %v), want claimed=true for policyB", claimB, claimedB, err)
	}
	// Releasing Policy B must NOT affect Policy A's claim.
	if err := deduper.ReleaseNotification(ctx, claimB); err != nil {
		t.Fatalf("ReleaseNotification policyB: %v", err)
	}
	if _, claimedA2, err := deduper.ClaimNotification(ctx, keyID, policyA, ruleA, resourcepolicy.WindowFixed, 1000, 5000, 1, 2050); err != nil || claimedA2 {
		t.Fatalf("policyA must stay claimed after policyB release: claimed=%v err=%v", claimedA2, err)
	}

	// Release allows re-claim.
	if err := deduper.ReleaseNotification(ctx, winningClaim); err != nil {
		t.Fatalf("ReleaseNotification: %v", err)
	}
	reclaim, reclaimed, err := deduper.ClaimNotification(ctx, keyID, policyA, ruleA, resourcepolicy.WindowFixed, 1000, 5000, 1, 2100)
	if err != nil || !reclaimed || reclaim.WindowEndMS != 5000 || reclaim.PolicyID != policyA {
		t.Fatalf("re-claim after release = (%+v, %v, %v); want true", reclaim, reclaimed, err)
	}

	// P1-04: Unfinalized 'claimed' row stays locked before stale TTL, can be atomically
	// reclaimed once >= DefaultNotificationStaleClaimTTLMS has elapsed, and once marked
	// 'delivered' is NEVER reclaimed or deleted by ReleaseNotification.
	if _, early, err := deduper.ClaimNotification(ctx, keyID, policyA, ruleA, resourcepolicy.WindowFixed, 1000, 5000, 1, 2100+ports.DefaultNotificationStaleClaimTTLMS-1); err != nil || early {
		t.Fatalf("claim before stale TTL = (%v, %v), want false", early, err)
	}
	staleAt := int64(2100) + ports.DefaultNotificationStaleClaimTTLMS
	var staleWG sync.WaitGroup
	staleResults := make(chan claimResult, 6)
	for range 6 {
		staleWG.Add(1)
		go func() {
			defer staleWG.Done()
			c, ok, cerr := deduper.ClaimNotification(ctx, keyID, policyA, ruleA, resourcepolicy.WindowFixed, 1000, 5000, 1, staleAt)
			if cerr != nil {
				t.Errorf("concurrent stale reclaim: %v", cerr)
				return
			}
			staleResults <- claimResult{claim: c, claimed: ok}
		}()
	}
	staleWG.Wait()
	close(staleResults)
	staleWins := 0
	var reclaimedWinner ports.NotificationClaim
	for r := range staleResults {
		if r.claimed {
			staleWins++
			reclaimedWinner = r.claim
		}
	}
	if staleWins != 1 {
		t.Fatalf("concurrent stale reclaim winners = %d, want 1", staleWins)
	}
	// Old claim whose lease was reclaimed must fail MarkNotificationDelivered with ErrNotificationClaimLost.
	if err := deduper.MarkNotificationDelivered(ctx, reclaim, staleAt+10); !errors.Is(err, ports.ErrNotificationClaimLost) {
		t.Fatalf("stale loser MarkNotificationDelivered err = %v, want ErrNotificationClaimLost", err)
	}
	// Winner marks delivered (and re-marking is idempotent).
	if err := deduper.MarkNotificationDelivered(ctx, reclaimedWinner, staleAt+20); err != nil {
		t.Fatalf("MarkNotificationDelivered winner: %v", err)
	}
	if err := deduper.MarkNotificationDelivered(ctx, reclaimedWinner, staleAt+25); err != nil {
		t.Fatalf("MarkNotificationDelivered idempotent repeat: %v", err)
	}
	// ReleaseNotification must NOT delete an already-delivered row, and even after TTL
	// delivered rows are never reclaimed.
	if err := deduper.ReleaseNotification(ctx, reclaimedWinner); err != nil {
		t.Fatalf("ReleaseNotification on delivered row: %v", err)
	}
	if _, afterDelivered, err := deduper.ClaimNotification(ctx, keyID, policyA, ruleA, resourcepolicy.WindowFixed, 1000, 5000, 1, staleAt+ports.DefaultNotificationStaleClaimTTLMS*10); err != nil || afterDelivered {
		t.Fatalf("re-claim after delivered = (%v, %v), want false", afterDelivered, err)
	}

	// Rolling-window notification dedupe: concurrent claims allow only 1 winner,
	// overlapping windows are suppressed, cross-policy same RuleID+Revision stays isolated,
	// roll-off replaces in place (bounded 1 row), and ReleaseNotification restores the
	// previous rolling cycle (preserving its delivered status) on failure.
	var rollWG sync.WaitGroup
	rollResults := make(chan claimResult, 8)
	for i := range 8 {
		rollWG.Add(1)
		go func(offset int64) {
			defer rollWG.Done()
			claim, claimed, claimErr := deduper.ClaimNotification(ctx, keyID, policyA, ruleB, resourcepolicy.WindowRolling, 1000+offset*10, 6000+offset*10, 1, 6000+offset)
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
	if err := deduper.MarkNotificationDelivered(ctx, firstRollClaim, firstRollClaim.NotifiedAtMS+5); err != nil {
		t.Fatalf("mark firstRollClaim delivered: %v", err)
	}
	// Cross-policy rolling window sharing same ruleB + revision 1 must NOT be suppressed.
	rollPolicyB, claimedRollB, err := deduper.ClaimNotification(ctx, keyID, policyB, ruleB, resourcepolicy.WindowRolling, 1000, 6000, 1, 6100)
	if err != nil || !claimedRollB {
		t.Fatalf("cross-policy rolling claimB = (%+v, %v, %v), want claimed=true", rollPolicyB, claimedRollB, err)
	}
	if err := deduper.MarkNotificationDelivered(ctx, rollPolicyB, 6105); err != nil {
		t.Fatalf("mark rollPolicyB delivered: %v", err)
	}

	countRollingRows := func(pid resourcepolicy.PolicyID) int {
		t.Helper()
		var n int
		if err := db.QueryRowContext(ctx, `select count(*) from gateway_quota_notification_dedupe where api_key_id = ? and policy_id = ? and rule_id = ? and policy_revision = 1`, keyID, pid, ruleB).Scan(&n); err != nil {
			t.Fatalf("count rolling rows: %v", err)
		}
		return n
	}
	if got := countRollingRows(policyA); got != 1 {
		t.Fatalf("rolling dedupe rows after first cycle = %d, want 1", got)
	}
	// Overlapping rolling window (start < existing end) must be suppressed.
	if _, claimed, err := deduper.ClaimNotification(ctx, keyID, policyA, ruleB, resourcepolicy.WindowRolling, firstRollClaim.WindowEndMS-1, firstRollClaim.WindowEndMS+4999, 1, 7000); err != nil || claimed {
		t.Fatalf("overlapping rolling claim = (%v, %v), want false", claimed, err)
	}
	// Rolled-off window (start >= existing end) claims and replaces row in place.
	secondClaim, claimed, err := deduper.ClaimNotification(ctx, keyID, policyA, ruleB, resourcepolicy.WindowRolling, firstRollClaim.WindowEndMS, firstRollClaim.WindowEndMS+5000, 1, 12000)
	if err != nil || !claimed || !secondClaim.HadPrevious || secondClaim.PreviousStatus != ports.NotificationStatusDelivered {
		t.Fatalf("rolled-off claim = (%+v, %v, %v), want claimed with HadPrevious=true PreviousStatus=delivered", secondClaim, claimed, err)
	}
	if got := countRollingRows(policyA); got != 1 {
		t.Fatalf("rolling dedupe rows after replacement = %d, want 1", got)
	}
	// Delivery failure rollback restores the first rolling cycle row (with delivered status intact).
	if err := deduper.ReleaseNotification(ctx, secondClaim); err != nil {
		t.Fatalf("ReleaseNotification rolling replacement: %v", err)
	}
	if got := countRollingRows(policyA); got != 1 {
		t.Fatalf("rolling dedupe rows after release restore = %d, want 1", got)
	}
	// Earlier overlapping cycle remains suppressed even past stale TTL (because predecessor was restored as delivered).
	if _, claimed, err := deduper.ClaimNotification(ctx, keyID, policyA, ruleB, resourcepolicy.WindowRolling, firstRollClaim.WindowEndMS-1, firstRollClaim.WindowEndMS+4999, 1, 12100+ports.DefaultNotificationStaleClaimTTLMS*5); err != nil || claimed {
		t.Fatalf("restored delivered predecessor must still suppress cycle 1: claimed=%v err=%v", claimed, err)
	}
	// Retry of rolled-off cycle claims, then simulate crash (never marked delivered) -> stale reclaim succeeds after TTL.
	crashedClaim, claimed, err := deduper.ClaimNotification(ctx, keyID, policyA, ruleB, resourcepolicy.WindowRolling, firstRollClaim.WindowEndMS, firstRollClaim.WindowEndMS+5000, 1, 12200)
	if err != nil || !claimed {
		t.Fatalf("retry of rolled-off cycle after release = (%+v, %v, %v), want true", crashedClaim, claimed, err)
	}
	// Live (non-stale) rolling claim B MUST NOT be replaced by either a retry of B
	// OR a later non-overlapping cycle C while B's lease is still active.
	if _, earlyRolling, err := deduper.ClaimNotification(ctx, keyID, policyA, ruleB, resourcepolicy.WindowRolling, firstRollClaim.WindowEndMS, firstRollClaim.WindowEndMS+5000, 1, 12200+ports.DefaultNotificationStaleClaimTTLMS-1); err != nil || earlyRolling {
		t.Fatalf("rolling claim before stale TTL = (%v, %v), want false", earlyRolling, err)
	}
	if _, nonOverlapWhileLive, err := deduper.ClaimNotification(ctx, keyID, policyA, ruleB, resourcepolicy.WindowRolling, firstRollClaim.WindowEndMS+10000, firstRollClaim.WindowEndMS+15000, 1, 12200+ports.DefaultNotificationStaleClaimTTLMS-1); err != nil || nonOverlapWhileLive {
		t.Fatalf("non-overlapping cycle C while cycle B lease is still live = (%v, %v), want false", nonOverlapWhileLive, err)
	}
	// P1-04 regression: while Cycle B is stale-claimed after TTL, replaying older
	// already-delivered Cycle A (windowStartMS < Cycle A's WindowEndMS) MUST stay
	// suppressed — stale crash recovery can NEVER re-deliver a previously delivered cycle.
	staleCheckTime := int64(12200) + ports.DefaultNotificationStaleClaimTTLMS
	if _, replayedCycleA, err := deduper.ClaimNotification(ctx, keyID, policyA, ruleB, resourcepolicy.WindowRolling, firstRollClaim.WindowStartMS, firstRollClaim.WindowEndMS, 1, staleCheckTime); err != nil || replayedCycleA {
		t.Fatalf("replay of already-delivered cycle A after cycle B crashed = (%v, %v), want false", replayedCycleA, err)
	}
	if _, replayedOverlapA, err := deduper.ClaimNotification(ctx, keyID, policyA, ruleB, resourcepolicy.WindowRolling, firstRollClaim.WindowEndMS-1, firstRollClaim.WindowEndMS+4999, 1, staleCheckTime); err != nil || replayedOverlapA {
		t.Fatalf("overlapping replay of cycle A after cycle B crashed = (%v, %v), want false", replayedOverlapA, err)
	}
	// Retrying Cycle B itself after TTL succeeds AND retains Cycle A as its delivered predecessor.
	reclaimedB, reclaimedRolling, err := deduper.ClaimNotification(ctx, keyID, policyA, ruleB, resourcepolicy.WindowRolling, firstRollClaim.WindowEndMS, firstRollClaim.WindowEndMS+5000, 1, staleCheckTime)
	if err != nil || !reclaimedRolling || !reclaimedB.HadPrevious || reclaimedB.PreviousEndMS != firstRollClaim.WindowEndMS || reclaimedB.PreviousStatus != ports.NotificationStatusDelivered {
		t.Fatalf("rolling stale reclaim after TTL = (%+v, %v, %v), want reclaimed with delivered predecessor Cycle A", reclaimedB, reclaimedRolling, err)
	}
	if got := countRollingRows(policyA); got != 1 {
		t.Fatalf("rolling dedupe rows after stale reclaim = %d, want 1", got)
	}
	// If reclaimed Cycle B fails Notify and releases, Cycle A's delivered row is restored
	// so replaying Cycle A still remains suppressed.
	if err := deduper.ReleaseNotification(ctx, reclaimedB); err != nil {
		t.Fatalf("ReleaseNotification reclaimed Cycle B: %v", err)
	}
	if _, replayedAfterRelease, err := deduper.ClaimNotification(ctx, keyID, policyA, ruleB, resourcepolicy.WindowRolling, firstRollClaim.WindowStartMS, firstRollClaim.WindowEndMS, 1, staleCheckTime+ports.DefaultNotificationStaleClaimTTLMS*5); err != nil || replayedAfterRelease {
		t.Fatalf("replay of Cycle A after releasing reclaimed Cycle B = (%v, %v), want false", replayedAfterRelease, err)
	}
}

func TestDecisionStorePruneNotificationsBoundedAndKeepsAuditImmutable(t *testing.T) {
	db, store := open(t)
	deduper, ok := store.(ports.NotificationDedupeStore)
	if !ok {
		t.Fatal("sqlite decisionstore must implement ports.NotificationDedupeStore")
	}
	ev1 := event()
	ev1.EvaluatedAtMS = 1000
	if _, _, err := store.Append(ctx, ev1); err != nil {
		t.Fatalf("append v1: %v", err)
	}
	ruleA, _ := resourcepolicy.NewRuleID()
	ruleB, _ := resourcepolicy.NewRuleID()
	rulePastA, _ := resourcepolicy.NewRuleID()
	rulePastB, _ := resourcepolicy.NewRuleID()
	ruleRecentBoth, _ := resourcepolicy.NewRuleID()
	ruleRecentDeliveredAt, _ := resourcepolicy.NewRuleID()
	ruleRecentNotifiedAt, _ := resourcepolicy.NewRuleID()
	ruleSupersededClaimedOld, _ := resourcepolicy.NewRuleID()
	ruleSupersededClaimedRecent, _ := resourcepolicy.NewRuleID()

	ev2 := event()
	ev2.DecisionID, _ = gatewaydecision.NewDecisionID()
	ev2.SchemaVersion = gatewaydecision.SchemaVersionV2
	ev2.RuleID = ruleA
	ev2.DedupeKey = gatewaydecision.DedupeKey("2222222222222222222222222222222222222222222222222222222222222222")
	ev2.EvaluatedAtMS = 2000
	if _, _, err := store.Append(ctx, ev2); err != nil {
		t.Fatalf("append v2: %v", err)
	}

	keyID := ev1.APIKeyID
	polID := ev1.PolicyID
	const beforeMS int64 = 50_000

	// 1) Seed 3 expired fixed-window delivered rows (window_end_ms < 50_000) -> pruned.
	for i, endMS := range []int64{10_000, 20_000, 30_000} {
		c, claimed, err := deduper.ClaimNotification(ctx, keyID, polID, ruleA, resourcepolicy.WindowFixed, endMS-5_000, endMS, 2, endMS-1_000)
		if err != nil || !claimed {
			t.Fatalf("seed expired row %d: claimed=%v err=%v", i, claimed, err)
		}
		if err := deduper.MarkNotificationDelivered(ctx, c, endMS-500); err != nil {
			t.Fatalf("deliver expired row %d: %v", i, err)
		}
	}

	// 2) Seed 1 active rev-2 fixed-window delivered row (window_end_ms >= 50_000) -> retained.
	activeClaim, claimed, err := deduper.ClaimNotification(ctx, keyID, polID, ruleB, resourcepolicy.WindowFixed, 45_000, 60_000, 2, 46_000)
	if err != nil || !claimed {
		t.Fatalf("seed active row: claimed=%v err=%v", claimed, err)
	}
	if err := deduper.MarkNotificationDelivered(ctx, activeClaim, 46_100); err != nil {
		t.Fatalf("deliver active row: %v", err)
	}

	// 3) Seed 2 superseded rev-1 delivered rows past the cutoff
	// (notified_at_ms < 50_000 && delivered_at_ms < 50_000, with window_end_ms > 50_000) -> pruned in bounded batches.
	for i, tc := range []struct {
		ruleID      resourcepolicy.RuleID
		notifiedMS  int64
		deliveredMS int64
	}{
		{rulePastA, 41_000, 42_000},
		{rulePastB, 42_000, 43_000},
	} {
		c, ok, err := deduper.ClaimNotification(ctx, keyID, polID, tc.ruleID, resourcepolicy.WindowRolling, 40_000, 90_000, 1, tc.notifiedMS)
		if err != nil || !ok {
			t.Fatalf("seed past superseded row %d: claimed=%v err=%v", i, ok, err)
		}
		if err := deduper.MarkNotificationDelivered(ctx, c, tc.deliveredMS); err != nil {
			t.Fatalf("deliver past superseded row %d: %v", i, err)
		}
	}

	// 4) Seed recent superseded rev-1 delivered rows -> MUST be retained at beforeMS=50_000:
	//    - both notified_at_ms >= beforeMS and delivered_at_ms >= beforeMS (56_000 / 56_100)
	//    - notified_at_ms < beforeMS but delivered_at_ms == beforeMS (49_000 / 50_000)
	//    - notified_at_ms == beforeMS but delivered_at_ms < beforeMS (50_000 / 49_000, clock-skew guard)
	for i, tc := range []struct {
		ruleID      resourcepolicy.RuleID
		windowStart int64
		notifiedMS  int64
		deliveredMS int64
	}{
		{ruleRecentBoth, 55_000, 56_000, 56_100},
		{ruleRecentDeliveredAt, 48_000, 49_000, beforeMS},
		{ruleRecentNotifiedAt, 48_500, beforeMS, 49_000},
	} {
		c, ok, err := deduper.ClaimNotification(ctx, keyID, polID, tc.ruleID, resourcepolicy.WindowRolling, tc.windowStart, 90_000, 1, tc.notifiedMS)
		if err != nil || !ok {
			t.Fatalf("seed recent superseded row %d: claimed=%v err=%v", i, ok, err)
		}
		if err := deduper.MarkNotificationDelivered(ctx, c, tc.deliveredMS); err != nil {
			t.Fatalf("deliver recent superseded row %d: %v", i, err)
		}
	}

	// 5) Seed unfinalized 'claimed' rows on superseded rev-1 with window_end_ms >= beforeMS
	// (both notified_at_ms < beforeMS and notified_at_ms >= beforeMS) -> MUST NOT be deleted by superseded-delivered branch.
	if _, ok, err := deduper.ClaimNotification(ctx, keyID, polID, ruleSupersededClaimedOld, resourcepolicy.WindowRolling, 40_000, 90_000, 1, 41_000); err != nil || !ok {
		t.Fatalf("seed superseded claimed old row: claimed=%v err=%v", ok, err)
	}
	if _, ok, err := deduper.ClaimNotification(ctx, keyID, polID, ruleSupersededClaimedRecent, resourcepolicy.WindowRolling, 55_000, 90_000, 1, 56_000); err != nil || !ok {
		t.Fatalf("seed superseded claimed recent row: claimed=%v err=%v", ok, err)
	}

	// Advance policy revision to 2 so all rev-1 rows are superseded while window_end_ms=90_000 > beforeMS.
	if _, err := db.ExecContext(ctx, `update gateway_quota_policies set revision = 2 where id = ?`, polID); err != nil {
		t.Fatalf("bump policy revision: %v", err)
	}

	// Bounded batches (batchLimit=2) delete the 5 eligible rows across 3 calls (2 + 2 + 1),
	// leaving all 6 non-eligible rows intact.
	pruned1, err := deduper.PruneNotifications(ctx, beforeMS, 2)
	if err != nil || pruned1 != 2 {
		t.Fatalf("first bounded prune = (%d, %v), want (2, nil)", pruned1, err)
	}
	pruned2, err := deduper.PruneNotifications(ctx, beforeMS, 2)
	if err != nil || pruned2 != 2 {
		t.Fatalf("second bounded prune = (%d, %v), want (2, nil)", pruned2, err)
	}
	pruned3, err := deduper.PruneNotifications(ctx, beforeMS, 2)
	if err != nil || pruned3 != 1 {
		t.Fatalf("third bounded prune = (%d, %v), want (1, nil)", pruned3, err)
	}
	pruned4, err := deduper.PruneNotifications(ctx, beforeMS, 10)
	if err != nil || pruned4 != 0 {
		t.Fatalf("fourth prune = (%d, %v), want (0, nil)", pruned4, err)
	}

	hasRuleRow := func(ruleID resourcepolicy.RuleID) bool {
		t.Helper()
		var n int
		if err := db.QueryRowContext(ctx, `select count(*) from gateway_quota_notification_dedupe where rule_id = ?`, ruleID).Scan(&n); err != nil {
			t.Fatalf("query rule %s: %v", ruleID, err)
		}
		return n == 1
	}
	for _, prunedRule := range []resourcepolicy.RuleID{ruleA, rulePastA, rulePastB} {
		if hasRuleRow(prunedRule) {
			t.Fatalf("expected rule %s to be pruned at beforeMS=%d", prunedRule, beforeMS)
		}
	}
	for _, retainedRule := range []resourcepolicy.RuleID{
		ruleB,
		ruleRecentBoth,
		ruleRecentDeliveredAt,
		ruleRecentNotifiedAt,
		ruleSupersededClaimedOld,
		ruleSupersededClaimedRecent,
	} {
		if !hasRuleRow(retainedRule) {
			t.Fatalf("expected rule %s to be retained at beforeMS=%d", retainedRule, beforeMS)
		}
	}

	// Advancing cutoff to 50_001 prunes the two exact-50_000 boundary superseded delivered rows,
	// while 56_000/56_100 remains retained until cutoff > 56_100.
	if n, err := deduper.PruneNotifications(ctx, beforeMS+1, 10); err != nil || n != 2 {
		t.Fatalf("prune at beforeMS+1 = (%d, %v), want (2, nil)", n, err)
	}
	if n, err := deduper.PruneNotifications(ctx, 56_100, 10); err != nil || n != 0 {
		t.Fatalf("prune at exact delivered_at_ms=56_100 = (%d, %v), want (0, nil)", n, err)
	}
	if n, err := deduper.PruneNotifications(ctx, 56_101, 10); err != nil || n != 1 {
		t.Fatalf("prune past 56_100 = (%d, %v), want (1, nil)", n, err)
	}
	if hasRuleRow(ruleRecentBoth) {
		t.Fatalf("expected ruleRecentBoth to be pruned once beforeMS > max(notified_at_ms, delivered_at_ms)")
	}
	for _, stillRetained := range []resourcepolicy.RuleID{ruleB, ruleSupersededClaimedOld, ruleSupersededClaimedRecent} {
		if !hasRuleRow(stillRetained) {
			t.Fatalf("expected non-expired active/claimed rule %s to remain retained", stillRetained)
		}
	}

	// Immutable decision audit tables must remain completely untouched.
	var v1Count, v2Count int
	if err := db.QueryRowContext(ctx, `select count(*) from gateway_quota_decision_events_v1`).Scan(&v1Count); err != nil {
		t.Fatalf("count v1 events: %v", err)
	}
	if err := db.QueryRowContext(ctx, `select count(*) from gateway_quota_decision_events_v2`).Scan(&v2Count); err != nil {
		t.Fatalf("count v2 events: %v", err)
	}
	if v1Count != 1 || v2Count != 1 {
		t.Fatalf("immutable audit counts changed after prune: v1=%d v2=%d, want 1 and 1", v1Count, v2Count)
	}
	if loadedV1, err := store.LoadByID(ctx, ev1.DecisionID); err != nil || loadedV1.DecisionID != ev1.DecisionID {
		t.Fatalf("v1 audit event altered after prune: %+v err=%v", loadedV1, err)
	}
	if loadedV2, err := store.LoadByID(ctx, ev2.DecisionID); err != nil || loadedV2.DecisionID != ev2.DecisionID {
		t.Fatalf("v2 audit event altered after prune: %+v err=%v", loadedV2, err)
	}
}
