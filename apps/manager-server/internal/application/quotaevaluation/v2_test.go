package quotaevaluation

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	decisions "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/adapters/sqlite/decisionstore"
	observation "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/adapters/sqlite/quotaobservation"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/gatewaydecision"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/ports/decisionstore"
)

type recordingNotifySink struct {
	mu            sync.Mutex
	notifications []QuotaNotification
	failNext      int
}

func (s *recordingNotifySink) Notify(_ context.Context, n QuotaNotification) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failNext > 0 {
		s.failNext--
		return errors.New("simulated transient delivery failure")
	}
	s.notifications = append(s.notifications, n)
	return nil
}

func (s *recordingNotifySink) snapshot() []QuotaNotification {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]QuotaNotification, len(s.notifications))
	copy(out, s.notifications)
	return out
}

func TestV2MultiWindowIndependentEvaluationReplayAndNotifyDedupe(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	sink := &recordingNotifySink{}
	f.e = New(observation.New(f.db), decisions.New(f.db)).WithNotifySink(sink)

	r5h, _ := resourcepolicy.NewRuleID()
	r24h, _ := resourcepolicy.NewRuleID()
	r7d, _ := resourcepolicy.NewRuleID()
	rTok24h, _ := resourcepolicy.NewRuleID()

	dur5h := int64(5 * 3600 * 1000)
	dur24h := int64(24 * 3600 * 1000)
	dur7d := int64(7 * 24 * 3600 * 1000)
	anchor := int64(1_700_000_000_000)

	// Fixed 5h (limit 2), fixed 24h (limit 3), fixed 7d (limit 10), fixed 24h token (limit 250).
	f.exec(`insert into gateway_quota_policy_rules_v2
		(policy_id, rule_id, position, metric, limit_value, window_kind, duration_ms, anchor_at_ms, timezone)
		values
		(?, ?, 0, 'request', 2, 'fixed', ?, ?, ''),
		(?, ?, 1, 'request', 3, 'fixed', ?, ?, ''),
		(?, ?, 2, 'request', 10, 'fixed', ?, ?, ''),
		(?, ?, 3, 'token', 250, 'fixed', ?, ?, '')`,
		policyID, r5h, dur5h, anchor,
		policyID, r24h, dur24h, anchor,
		policyID, r7d, dur7d, anchor,
		policyID, rTok24h, dur24h, anchor)

	// Event 1: 100 tokens -> all 4 rules within_limit, zero notifications.
	f.event(1, "ev1", anchor+1000, 100, 0, "mapped", keyA)
	res1, err := f.e.EvaluateUsageEvent(ctx, 1, anchor+1500)
	if err != nil {
		t.Fatalf("eval 1: %v", err)
	}
	if res1.Status != StatusEvaluated || len(res1.Events) != 4 {
		t.Fatalf("eval 1 = %+v, want 4 v2 events", res1)
	}
	for _, ev := range res1.Events {
		if ev.SchemaVersion != gatewaydecision.SchemaVersionV2 || ev.RuleID == "" {
			t.Fatalf("expected schema v2 event with RuleID: %+v", ev)
		}
		if ev.Outcome != gatewaydecision.OutcomeWithinLimit {
			t.Fatalf("event 1 rule %s outcome = %s, want within_limit", ev.RuleID, ev.Outcome)
		}
	}
	if got := len(sink.snapshot()); got != 0 {
		t.Fatalf("notifications after event 1 = %d, want 0", got)
	}

	// Event 2: 200 tokens (total 2 requests, 300 tokens) -> r5h and rTok24h reach threshold;
	// simulate transient failure on first notification delivery and verify retry delivers
	// without duplicating decision events.
	f.event(2, "ev2", anchor+2000, 200, 0, "mapped", keyA)
	sink.failNext = 1
	if _, err := f.e.EvaluateUsageEvent(ctx, 2, anchor+2500); err == nil {
		t.Fatal("expected transient notification error on first attempt")
	}

	// Retry event 2 -> succeeds, both r5h and rTok24h notify once.
	res2, err := f.e.EvaluateUsageEvent(ctx, 2, anchor+2600)
	if err != nil {
		t.Fatalf("retry eval 2: %v", err)
	}
	if len(res2.Events) != 4 {
		t.Fatalf("retry eval 2 events = %d, want 4", len(res2.Events))
	}
	byRule := make(map[resourcepolicy.RuleID]gatewaydecision.QuotaDecisionEvent, 4)
	for _, ev := range res2.Events {
		byRule[ev.RuleID] = ev
	}
	if byRule[r5h].Outcome != gatewaydecision.OutcomeNotifyRequired ||
		byRule[r24h].Outcome != gatewaydecision.OutcomeWithinLimit ||
		byRule[r7d].Outcome != gatewaydecision.OutcomeWithinLimit ||
		byRule[rTok24h].Outcome != gatewaydecision.OutcomeNotifyRequired {
		t.Fatalf("unexpected outcomes on event 2: %+v", byRule)
	}
	if got := len(sink.snapshot()); got != 2 {
		t.Fatalf("notifications after event 2 retry = %d, want 2", got)
	}

	// Replay event 2 -> idempotent: same DecisionIDs, zero additional notifications.
	replay2, err := f.e.EvaluateUsageEvent(ctx, 2, anchor+2700)
	if err != nil {
		t.Fatalf("replay eval 2: %v", err)
	}
	for i := range res2.Events {
		if replay2.Events[i].DecisionID != res2.Events[i].DecisionID {
			t.Fatalf("replay DecisionID mismatch at %d: %s != %s", i, replay2.Events[i].DecisionID, res2.Events[i].DecisionID)
		}
	}
	if got := len(sink.snapshot()); got != 2 {
		t.Fatalf("notifications after replay = %d, want 2 (deduped)", got)
	}

	// Event 3 in same 5h + 24h window: r5h and rTok24h already notified (deduped!),
	// while r24h newly crosses limit 3 -> exactly 1 new notification (total 3).
	f.event(3, "ev3", anchor+3000, 50, 0, "mapped", keyA)
	res3, err := f.e.EvaluateUsageEvent(ctx, 3, anchor+3500)
	if err != nil {
		t.Fatalf("eval 3: %v", err)
	}
	if len(res3.Events) != 4 {
		t.Fatalf("eval 3 events = %d, want 4", len(res3.Events))
	}
	notifs := sink.snapshot()
	if len(notifs) != 3 {
		t.Fatalf("notifications after event 3 = %d, want 3: %+v", len(notifs), notifs)
	}
	if notifs[2].RuleID != r24h {
		t.Fatalf("third notification RuleID = %s, want %s", notifs[2].RuleID, r24h)
	}

	// Policy revision bump (revision 1 -> 2): next event in the same window triggers
	// fresh notification for the new policyRevision.
	f.exec(`update gateway_quota_policies set revision = 2, updated_at_ms = 2 where id = ?`, policyID)
	f.event(4, "ev4", anchor+4000, 50, 0, "mapped", keyA)
	if _, err := f.e.EvaluateUsageEvent(ctx, 4, anchor+4500); err != nil {
		t.Fatalf("eval 4 after policy rev bump: %v", err)
	}
	if got := len(sink.snapshot()); got != 6 {
		t.Fatalf("notifications after policy revision bump = %d, want 6 (3 rules x new rev)", got)
	}

	// Next 5h window: r5h starts a new windowStartMS -> notifies once for the new window.
	nextWindowStart := anchor + dur5h
	f.event(5, "ev5", nextWindowStart+1000, 10, 0, "mapped", keyA)
	f.event(6, "ev6", nextWindowStart+2000, 10, 0, "mapped", keyA)
	if _, err := f.e.EvaluateUsageEvent(ctx, 5, nextWindowStart+1500); err != nil {
		t.Fatalf("eval 5: %v", err)
	}
	beforeNext5hNotify := len(sink.snapshot())
	if _, err := f.e.EvaluateUsageEvent(ctx, 6, nextWindowStart+2500); err != nil {
		t.Fatalf("eval 6: %v", err)
	}
	afterNext5hNotify := sink.snapshot()
	if len(afterNext5hNotify) != beforeNext5hNotify+1 || afterNext5hNotify[len(afterNext5hNotify)-1].RuleID != r5h {
		t.Fatalf("expected 1 new notification for r5h in next window, got delta=%d", len(afterNext5hNotify)-beforeNext5hNotify)
	}
}

func TestV1PolicyKeepsSchemaV1AndSkipsNotifySink(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	sink := &recordingNotifySink{}
	f.e = New(observation.New(f.db), decisions.New(f.db)).WithNotifySink(sink)

	f.rule("request", 1, 1000)
	f.event(1, "v1ev", 5000, 10, 0, "mapped", keyA)

	res, err := f.e.EvaluateUsageEvent(ctx, 1, 5500)
	if err != nil {
		t.Fatalf("v1 eval: %v", err)
	}
	if len(res.Events) != 1 || res.Events[0].SchemaVersion != gatewaydecision.SchemaVersion || res.Events[0].RuleID != "" {
		t.Fatalf("expected v1 schema event without RuleID: %+v", res.Events)
	}
	if res.Events[0].Outcome != gatewaydecision.OutcomeNotifyRequired {
		t.Fatalf("outcome = %s, want notify_required", res.Events[0].Outcome)
	}
	if got := len(sink.snapshot()); got != 0 {
		t.Fatalf("v1 policy must not trigger v2 notify sink, got %d", got)
	}
}

func TestV2TrafficOnlyPolicySkippedWithNoQuotaRules(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	rRPM, _ := resourcepolicy.NewRuleID()
	f.exec(`update gateway_quota_policies set traffic_json = ? where id = ?`,
		`{"rpm":60,"burst":10,"rpmRuleId":"`+string(rRPM)+`"}`, policyID)
	f.event(1, "tr1", 5000, 10, 0, "mapped", keyA)

	res, err := f.e.EvaluateUsageEvent(ctx, 1, 5500)
	if err != nil {
		t.Fatalf("traffic-only eval: %v", err)
	}
	if res.Status != StatusSkipped || res.Reason != "no_quota_rules" {
		t.Fatalf("traffic-only eval = %+v, want skipped/no_quota_rules", res)
	}
}

func TestV2RollingWindowNotificationDedupeBoundedRowAndRolloff(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	sink := &recordingNotifySink{}
	f.e = New(observation.New(f.db), decisions.New(f.db)).WithNotifySink(sink)

	r5h, _ := resourcepolicy.NewRuleID()
	dur5h := int64(5 * 3600 * 1000)
	base := time.Date(2026, 3, 10, 0, 0, 0, 0, time.UTC).UnixMilli()

	f.exec(`insert into gateway_quota_policy_rules_v2
		(policy_id, rule_id, position, metric, limit_value, window_kind, duration_ms, timezone)
		values (?, ?, 0, 'request', 2, 'rolling', ?, '')`,
		policyID, r5h, dur5h)

	countDedupeRows := func() int {
		t.Helper()
		var n int
		if err := f.db.QueryRowContext(ctx, `select count(*) from gateway_quota_notification_dedupe`).Scan(&n); err != nil {
			t.Fatalf("count dedupe rows: %v", err)
		}
		return n
	}

	// Cycle 1: events 1..5 all within a 5h rolling window (limit=2).
	// Event 1 -> within_limit; events 2, 3, 4, 5 -> all notify_required, but only 1 notification sent
	// and the dedupe table holds strictly 1 bounded row.
	f.event(1, "roll-1", base+1000, 10, 0, "mapped", keyA)
	if _, err := f.e.EvaluateUsageEvent(ctx, 1, base+1500); err != nil {
		t.Fatalf("eval 1: %v", err)
	}
	if got := len(sink.snapshot()); got != 0 {
		t.Fatalf("notifications after event 1 = %d, want 0", got)
	}

	for i := int64(2); i <= 5; i++ {
		ts := base + i*60_000
		f.event(i, "roll-"+string(rune('0'+i)), ts, 10, 0, "mapped", keyA)
		res, err := f.e.EvaluateUsageEvent(ctx, i, ts+500)
		if err != nil {
			t.Fatalf("eval %d: %v", i, err)
		}
		if len(res.Events) != 1 || res.Events[0].Outcome != gatewaydecision.OutcomeNotifyRequired {
			t.Fatalf("eval %d outcome = %+v, want notify_required", i, res.Events)
		}
	}
	if got := len(sink.snapshot()); got != 1 {
		t.Fatalf("notifications during overlapping rolling cycle 1 = %d, want 1", got)
	}
	if got := countDedupeRows(); got != 1 {
		t.Fatalf("dedupe row count during rolling cycle 1 = %d, want 1", got)
	}

	// Cycle 2: advance well past 5h after event 2's windowEndMS (base + 2*60_000 + 1)
	// so newWindowStartMS >= prevWindowEndMS.
	cycle2Base := base + dur5h + 10*60_000
	f.event(6, "roll-6", cycle2Base, 10, 0, "mapped", keyA)
	res6, err := f.e.EvaluateUsageEvent(ctx, 6, cycle2Base+500)
	if err != nil {
		t.Fatalf("eval 6: %v", err)
	}
	if len(res6.Events) != 1 || res6.Events[0].Outcome != gatewaydecision.OutcomeWithinLimit {
		t.Fatalf("eval 6 outcome = %+v, want within_limit (1 event in rolled-off 5h window)", res6.Events)
	}

	// Event 7 crosses limit 2 again after roll-off. First fail delivery transiently
	// to verify ReleaseNotification restores cycle 1 state without losing dedupe protection,
	// then retry and verify 2nd notification is sent with still strictly 1 row in dedupe table.
	f.event(7, "roll-7", cycle2Base+60_000, 10, 0, "mapped", keyA)
	sink.failNext = 1
	if _, err := f.e.EvaluateUsageEvent(ctx, 7, cycle2Base+60_500); err == nil {
		t.Fatal("expected transient delivery failure on cycle 2 first attempt")
	}
	if got := countDedupeRows(); got != 1 {
		t.Fatalf("dedupe row count after failed cycle 2 rollback = %d, want 1 (restored predecessor)", got)
	}
	// Replaying an overlapping cycle 1 event must still be suppressed by the restored predecessor.
	if _, err := f.e.EvaluateUsageEvent(ctx, 5, cycle2Base+60_600); err != nil {
		t.Fatalf("replay cycle 1 event 5 after cycle 2 failure: %v", err)
	}
	if got := len(sink.snapshot()); got != 1 {
		t.Fatalf("notifications after cycle 1 replay = %d, want 1", got)
	}

	// Retry event 7 -> succeeds, delivers 2nd notification, dedupe table stays at 1 row.
	if _, err := f.e.EvaluateUsageEvent(ctx, 7, cycle2Base+61_000); err != nil {
		t.Fatalf("retry eval 7: %v", err)
	}
	if got := len(sink.snapshot()); got != 2 {
		t.Fatalf("notifications after rolled-off cycle 2 = %d, want 2", got)
	}
	if got := countDedupeRows(); got != 1 {
		t.Fatalf("dedupe row count after cycle 2 = %d, want 1", got)
	}

	// Event 8 still inside cycle 2 -> suppressed, still 2 notifications and 1 row.
	f.event(8, "roll-8", cycle2Base+120_000, 10, 0, "mapped", keyA)
	if _, err := f.e.EvaluateUsageEvent(ctx, 8, cycle2Base+120_500); err != nil {
		t.Fatalf("eval 8: %v", err)
	}
	if got := len(sink.snapshot()); got != 2 {
		t.Fatalf("notifications after cycle 2 overlapping event 8 = %d, want 2", got)
	}
	if got := countDedupeRows(); got != 1 {
		t.Fatalf("dedupe row count after cycle 2 overlapping event 8 = %d, want 1", got)
	}
}

func TestV2MultiWindowIsolatesSourceIncompleteAndIncompleteCoverageDays(t *testing.T) {
	dur5h := int64(5 * 3600 * 1000)
	dur30d := int64(30 * 24 * 3600 * 1000)
	now := time.Date(2026, 3, 25, 12, 0, 0, 0, time.UTC).UnixMilli()
	tenDaysAgo := time.Date(2026, 3, 15, 10, 0, 0, 0, time.UTC).UnixMilli()

	t.Run("archived raw source missing in 30d does not block 5h evaluation and alert", func(t *testing.T) {
		ctx := context.Background()
		f := newFixture(t)
		sink := &recordingNotifySink{}
		f.e = New(observation.New(f.db), decisions.New(f.db)).WithNotifySink(sink)

		r5h, _ := resourcepolicy.NewRuleID()
		r30d, _ := resourcepolicy.NewRuleID()
		f.exec(`insert into gateway_quota_policy_rules_v2
			(policy_id, rule_id, position, metric, limit_value, window_kind, duration_ms, timezone)
			values
			(?, ?, 0, 'request', 2, 'rolling', ?, ''),
			(?, ?, 1, 'request', 100, 'rolling', ?, '')`,
			policyID, r5h, dur5h,
			policyID, r30d, dur30d)

		// Projected row 10 days ago without raw usage_events row -> triggers ErrSourceIncomplete
		// for the 30d window while leaving the 5h window completely intact.
		f.exec(`insert into gateway_usage_identity_projection_v1
			(usage_event_id, event_hash, evidence_timestamp_ms, api_key_state, api_key_id, credential_state, schema_version, projected_at_ms)
			values (1, 'archived-old', ?, 'mapped', ?, 'unknown', 1, 1)`, tenDaysAgo, keyA)

		f.event(2, "fresh-1", now-60_000, 10, 0, "mapped", keyA)
		f.event(3, "fresh-2", now, 10, 0, "mapped", keyA)

		res, err := f.e.EvaluateUsageEvent(ctx, 3, now+500)
		if err != nil {
			t.Fatalf("EvaluateUsageEvent: %v", err)
		}
		if res.Status != StatusEvaluated || len(res.Events) != 2 {
			t.Fatalf("result = %+v, want 2 evaluated v2 events", res)
		}
		byRule := map[resourcepolicy.RuleID]gatewaydecision.QuotaDecisionEvent{}
		for _, ev := range res.Events {
			byRule[ev.RuleID] = ev
		}
		ev30d := byRule[r30d]
		if ev30d.Outcome != gatewaydecision.OutcomeIndeterminate || ev30d.ReasonCode != "usage_source_incomplete" || ev30d.ObservedValue != nil {
			t.Fatalf("30d event = %+v, want indeterminate/usage_source_incomplete with nil observed", ev30d)
		}
		ev5h := byRule[r5h]
		if ev5h.Outcome != gatewaydecision.OutcomeNotifyRequired || ev5h.ReasonCode != "limit_reached" || ev5h.ObservedValue == nil || *ev5h.ObservedValue != 2 {
			t.Fatalf("5h event = %+v, want notify_required/limit_reached observed=2", ev5h)
		}
		notifs := sink.snapshot()
		if len(notifs) != 1 || notifs[0].RuleID != r5h {
			t.Fatalf("notifications = %+v, want exactly 1 notification for 5h rule %s", notifs, r5h)
		}
	})

	t.Run("incomplete coverage day in 30d does not block 5h evaluation and alert", func(t *testing.T) {
		ctx := context.Background()
		f := newFixture(t)
		sink := &recordingNotifySink{}
		f.e = New(observation.New(f.db), decisions.New(f.db)).WithNotifySink(sink)

		r5h, _ := resourcepolicy.NewRuleID()
		r30d, _ := resourcepolicy.NewRuleID()
		f.exec(`insert into gateway_quota_policy_rules_v2
			(policy_id, rule_id, position, metric, limit_value, window_kind, duration_ms, timezone)
			values
			(?, ?, 0, 'request', 2, 'rolling', ?, ''),
			(?, ?, 1, 'request', 100, 'rolling', ?, '')`,
			policyID, r5h, dur5h,
			policyID, r30d, dur30d)

		// Mark UTC day 2026-03-15 incomplete -> overlaps 30d window ending 2026-03-25T12:00Z,
		// does NOT overlap 5h window [07:00Z, 12:00Z].
		f.exec(`insert into usage_coverage_incomplete_days (day, reason, source, recorded_at_ms)
			values ('2026-03-15', 'reconcile_gap', 'test', 1000)`)

		f.event(1, "cov-1", now-60_000, 10, 0, "mapped", keyA)
		f.event(2, "cov-2", now, 10, 0, "mapped", keyA)

		res, err := f.e.EvaluateUsageEvent(ctx, 2, now+500)
		if err != nil {
			t.Fatalf("EvaluateUsageEvent: %v", err)
		}
		if res.Status != StatusEvaluated || len(res.Events) != 2 {
			t.Fatalf("result = %+v, want 2 evaluated v2 events", res)
		}
		byRule := map[resourcepolicy.RuleID]gatewaydecision.QuotaDecisionEvent{}
		for _, ev := range res.Events {
			byRule[ev.RuleID] = ev
		}
		ev30d := byRule[r30d]
		if ev30d.Outcome != gatewaydecision.OutcomeIndeterminate || ev30d.ReasonCode != "usage_coverage_incomplete_day" || ev30d.ObservedValue != nil {
			t.Fatalf("30d event = %+v, want indeterminate/usage_coverage_incomplete_day with nil observed", ev30d)
		}
		ev5h := byRule[r5h]
		if ev5h.Outcome != gatewaydecision.OutcomeNotifyRequired || ev5h.ReasonCode != "limit_reached" || ev5h.ObservedValue == nil || *ev5h.ObservedValue != 2 {
			t.Fatalf("5h event = %+v, want notify_required/limit_reached observed=2", ev5h)
		}
		notifs := sink.snapshot()
		if len(notifs) != 1 || notifs[0].RuleID != r5h {
			t.Fatalf("notifications = %+v, want exactly 1 notification for 5h rule %s", notifs, r5h)
		}
	})
}

func TestV2CrossPolicySameRuleIDAndRevisionDoesNotSuppressNotifications(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	sink := &recordingNotifySink{}
	f.e = New(observation.New(f.db), decisions.New(f.db)).WithNotifySink(sink)

	sharedFixedRule, _ := resourcepolicy.NewRuleID()
	sharedRollingRule, _ := resourcepolicy.NewRuleID()
	policyB, _ := resourcepolicy.NewPolicyID()
	dur1d := int64(24 * 3600 * 1000)
	dur5h := int64(5 * 3600 * 1000)
	anchor := time.Date(2026, 3, 10, 0, 0, 0, 0, time.UTC).UnixMilli()

	// Policy A (existing fixture policyID, rev 1) with shared caller-supplied rule IDs.
	f.exec(`insert into gateway_quota_policy_rules_v2
		(policy_id, rule_id, position, metric, limit_value, window_kind, duration_ms, anchor_at_ms, timezone)
		values (?, ?, 0, 'request', 1, 'fixed', ?, ?, '')`,
		policyID, sharedFixedRule, dur1d, anchor)
	f.exec(`insert into gateway_quota_policy_rules_v2
		(policy_id, rule_id, position, metric, limit_value, window_kind, duration_ms, timezone)
		values (?, ?, 1, 'request', 1, 'rolling', ?, '')`,
		policyID, sharedRollingRule, dur5h)

	// Policy B (distinct policy_id, SAME rev 1, SAME caller-supplied rule IDs).
	f.exec(`insert into gateway_quota_policies
		(id, revision, state, enforcement, action, created_at_ms, updated_at_ms)
		values (?, 1, 'active', 'observed', 'notify', 100, 100)`, policyB)
	f.exec(`insert into gateway_quota_policy_rules_v2
		(policy_id, rule_id, position, metric, limit_value, window_kind, duration_ms, anchor_at_ms, timezone)
		values (?, ?, 0, 'request', 1, 'fixed', ?, ?, '')`,
		policyB, sharedFixedRule, dur1d, anchor)
	f.exec(`insert into gateway_quota_policy_rules_v2
		(policy_id, rule_id, position, metric, limit_value, window_kind, duration_ms, timezone)
		values (?, ?, 1, 'request', 1, 'rolling', ?, '')`,
		policyB, sharedRollingRule, dur5h)

	// Event 1 under Policy A triggers both fixed + rolling notifications.
	f.event(1, "cross-1", anchor+1000, 10, 0, "mapped", keyA)
	if _, err := f.e.EvaluateUsageEvent(ctx, 1, anchor+1500); err != nil {
		t.Fatalf("eval under policy A: %v", err)
	}
	if got := len(sink.snapshot()); got != 2 {
		t.Fatalf("notifications after Policy A = %d, want 2", got)
	}

	// Switch keyA's binding from Policy A to Policy B (same RuleIDs & Revision=1).
	f.exec(`update gateway_api_key_policy_bindings set policy_id = ?, revision = 2, updated_at_ms = ? where api_key_id = ?`,
		policyB, anchor+2000, keyA)

	// Event 2 under Policy B MUST deliver both notifications (not suppressed by Policy A).
	f.event(2, "cross-2", anchor+3000, 10, 0, "mapped", keyA)
	if _, err := f.e.EvaluateUsageEvent(ctx, 2, anchor+3500); err != nil {
		t.Fatalf("eval under policy B: %v", err)
	}
	notifs := sink.snapshot()
	if len(notifs) != 4 {
		t.Fatalf("notifications after switching to Policy B = %d (%+v), want 4", len(notifs), notifs)
	}
	policyBCount := 0
	for _, n := range notifs {
		if n.PolicyID == policyB {
			policyBCount++
		}
	}
	if policyBCount != 2 {
		t.Fatalf("Policy B notifications = %d, want 2 (fixed + rolling)", policyBCount)
	}
}

type cancelingNotifySink struct {
	cancel context.CancelFunc
	err    error
	calls  int
}

func (s *cancelingNotifySink) Notify(_ context.Context, _ QuotaNotification) error {
	s.calls++
	if s.cancel != nil {
		s.cancel()
	}
	return s.err
}

type errorInjectingDedupeStore struct {
	inner      NotificationDedupeStore
	releaseErr error
	markErr    error
}

func (d *errorInjectingDedupeStore) ClaimNotification(
	ctx context.Context,
	apiKeyID identity.APIKeyID,
	policyID resourcepolicy.PolicyID,
	ruleID resourcepolicy.RuleID,
	windowKind resourcepolicy.WindowKind,
	windowStartMS int64,
	windowEndMS int64,
	policyRevision resourcepolicy.Revision,
	notifiedAtMS int64,
) (NotificationClaim, bool, error) {
	return d.inner.ClaimNotification(ctx, apiKeyID, policyID, ruleID, windowKind, windowStartMS, windowEndMS, policyRevision, notifiedAtMS)
}

func (d *errorInjectingDedupeStore) MarkNotificationDelivered(ctx context.Context, claim NotificationClaim, deliveredAtMS int64) error {
	if d.markErr != nil {
		return d.markErr
	}
	return d.inner.MarkNotificationDelivered(ctx, claim, deliveredAtMS)
}

func (d *errorInjectingDedupeStore) ReleaseNotification(ctx context.Context, claim NotificationClaim) error {
	if d.releaseErr != nil {
		return d.releaseErr
	}
	return d.inner.ReleaseNotification(ctx, claim)
}

func (d *errorInjectingDedupeStore) PruneNotifications(ctx context.Context, beforeMS int64, batchLimit int) (int64, error) {
	return d.inner.PruneNotifications(ctx, beforeMS, batchLimit)
}

func TestV2NotifyLifecycleCanceledContextErrorSurfacingAndCrashRecovery(t *testing.T) {
	dur1d := int64(24 * 3600 * 1000)
	anchor := time.Date(2026, 3, 10, 0, 0, 0, 0, time.UTC).UnixMilli()

	t.Run("canceled caller context still releases claim so retry succeeds", func(t *testing.T) {
		f := newFixture(t)
		rFixed, _ := resourcepolicy.NewRuleID()
		f.exec(`insert into gateway_quota_policy_rules_v2
			(policy_id, rule_id, position, metric, limit_value, window_kind, duration_ms, anchor_at_ms, timezone)
			values (?, ?, 0, 'request', 1, 'fixed', ?, ?, '')`,
			policyID, rFixed, dur1d, anchor)
		f.event(1, "cancel-1", anchor+1000, 10, 0, "mapped", keyA)

		reqCtx, cancel := context.WithCancel(context.Background())
		cancelSink := &cancelingNotifySink{cancel: cancel, err: context.Canceled}
		f.e = New(observation.New(f.db), decisions.New(f.db)).WithNotifySink(cancelSink)

		if _, err := f.e.EvaluateUsageEvent(reqCtx, 1, anchor+1500); !errors.Is(err, context.Canceled) {
			t.Fatalf("eval with canceling sink err = %v, want context.Canceled", err)
		}
		// Slot MUST have been released cleanly via independent context.WithoutCancel.
		var dedupeRows int
		if err := f.db.QueryRowContext(context.Background(), `select count(*) from gateway_quota_notification_dedupe`).Scan(&dedupeRows); err != nil {
			t.Fatalf("count dedupe: %v", err)
		}
		if dedupeRows != 0 {
			t.Fatalf("dedupe rows after canceled Notify = %d, want 0 (released cleanly)", dedupeRows)
		}

		// Retry delivers cleanly and marks status='delivered'.
		okSink := &recordingNotifySink{}
		f.e = New(observation.New(f.db), decisions.New(f.db)).WithNotifySink(okSink)
		if _, err := f.e.EvaluateUsageEvent(context.Background(), 1, anchor+2000); err != nil {
			t.Fatalf("retry eval: %v", err)
		}
		if got := len(okSink.snapshot()); got != 1 {
			t.Fatalf("retry notifications = %d, want 1", got)
		}
		var status string
		var deliveredAt int64
		if err := f.db.QueryRowContext(context.Background(), `select status, delivered_at_ms from gateway_quota_notification_dedupe`).Scan(&status, &deliveredAt); err != nil {
			t.Fatalf("select status: %v", err)
		}
		if status != decisionstore.NotificationStatusDelivered || deliveredAt != anchor+2000 {
			t.Fatalf("final status=(%q, %d), want (%q, %d)", status, deliveredAt, decisionstore.NotificationStatusDelivered, anchor+2000)
		}
	})

	t.Run("ReleaseNotification and MarkNotificationDelivered errors are surfaced", func(t *testing.T) {
		f := newFixture(t)
		rFixed, _ := resourcepolicy.NewRuleID()
		f.exec(`insert into gateway_quota_policy_rules_v2
			(policy_id, rule_id, position, metric, limit_value, window_kind, duration_ms, anchor_at_ms, timezone)
			values (?, ?, 0, 'request', 1, 'fixed', ?, ?, '')`,
			policyID, rFixed, dur1d, anchor)
		f.event(1, "err-1", anchor+1000, 10, 0, "mapped", keyA)

		notifyBoom := errors.New("notify webhook down")
		releaseBoom := errors.New("sqlite release failed")
		markBoom := errors.New("sqlite mark delivered failed")

		innerStore := decisions.New(f.db)
		innerDedupe := innerStore.(NotificationDedupeStore)
		wrapped := &errorInjectingDedupeStore{inner: innerDedupe, releaseErr: releaseBoom}
		f.e = New(observation.New(f.db), innerStore).WithNotifySink(&cancelingNotifySink{err: notifyBoom}, wrapped)

		err := func() error {
			_, evalErr := f.e.EvaluateUsageEvent(context.Background(), 1, anchor+1500)
			return evalErr
		}()
		if !errors.Is(err, notifyBoom) || !errors.Is(err, releaseBoom) {
			t.Fatalf("release failure must join both errors; got %v", err)
		}

		// Because ReleaseNotification failed above, the row is stuck in 'claimed' (simulating crash).
		// Re-evaluating before staleClaimTTL stays deduplicated; after staleClaimTTL reclaims and delivers.
		okSink := &recordingNotifySink{}
		f.e = New(observation.New(f.db), innerStore).WithNotifySink(okSink)
		if _, err := f.e.EvaluateUsageEvent(context.Background(), 1, anchor+1500+decisionstore.DefaultNotificationStaleClaimTTLMS-1); err != nil {
			t.Fatalf("eval before stale TTL: %v", err)
		}
		if got := len(okSink.snapshot()); got != 0 {
			t.Fatalf("notifications before stale TTL = %d, want 0", got)
		}
		// Reclaim after stale TTL with failing MarkNotificationDelivered surfaces markErr.
		wrappedMark := &errorInjectingDedupeStore{inner: innerDedupe, markErr: markBoom}
		f.e = New(observation.New(f.db), innerStore).WithNotifySink(okSink, wrappedMark)
		reclaimTime := anchor + 1500 + decisionstore.DefaultNotificationStaleClaimTTLMS
		if _, err := f.e.EvaluateUsageEvent(context.Background(), 1, reclaimTime); !errors.Is(err, markBoom) {
			t.Fatalf("eval with failing MarkNotificationDelivered err = %v, want %v", err, markBoom)
		}
		if got := len(okSink.snapshot()); got != 1 {
			t.Fatalf("notifications after stale reclaim = %d, want 1", got)
		}
		// After another stale TTL, reclaim succeeds AND marks delivered; subsequent replays stay deduplicated.
		f.e = New(observation.New(f.db), innerStore).WithNotifySink(okSink)
		finalTime := reclaimTime + decisionstore.DefaultNotificationStaleClaimTTLMS
		if _, err := f.e.EvaluateUsageEvent(context.Background(), 1, finalTime); err != nil {
			t.Fatalf("final recovery eval: %v", err)
		}
		if got := len(okSink.snapshot()); got != 2 {
			t.Fatalf("notifications after final recovery = %d, want 2", got)
		}
		if _, err := f.e.EvaluateUsageEvent(context.Background(), 1, finalTime+decisionstore.DefaultNotificationStaleClaimTTLMS*10); err != nil {
			t.Fatalf("replay after delivered: %v", err)
		}
		if got := len(okSink.snapshot()); got != 2 {
			t.Fatalf("delivered notification must never re-fire; got %d, want 2", got)
		}
	})
}

func TestV2EvaluateUsageEventFirstUseIgnoresStaleAndRemainsModelSymmetric(t *testing.T) {
	f := newFixture(t)
	f.e = New(observation.New(f.db), decisions.New(f.db))

	sourceHash := strings.Repeat("d", 64)
	f.exec(`insert into gateway_api_key_source_bindings
		(api_key_id, runtime_identity, api_key_hash, first_seen_at_ms, last_seen_at_ms, retired_at_ms)
		values (?, 'rt-phase3-iso', ?, 500, 1500, 2500)`, keyA, sourceHash)
	f.exec(`update gateway_usage_identity_projection_state set status='ready', last_processed_event_id=100,
		binding_revision=(select revision from gateway_source_binding_revision where id=1)
		where state_name='canonical_identity_v1'`)

	rAll, _ := resourcepolicy.NewRuleID()
	rModel, _ := resourcepolicy.NewRuleID()
	dur := int64(10_000)
	f.exec(`insert into gateway_quota_policy_rules_v2
		(policy_id, rule_id, position, metric, limit_value, window_kind, duration_ms, anchor_at_ms, timezone, model_selector)
		values
		(?, ?, 0, 'token', 200, 'first_use', ?, null, '', ''),
		(?, ?, 1, 'token', 200, 'first_use', ?, null, '', 'gpt-4o')`,
		policyID, rAll, dur,
		policyID, rModel, dur)

	seedEvent := func(id int64, evHash string, tsMS, tokens int64, state, keyID, srcHash string) {
		f.exec(`insert into usage_events (id, event_hash, timestamp_ms, timestamp, model, requested_model, total_tokens, failed, created_at_ms)
			values (?, ?, ?, '2026-01-01T00:00:00Z', 'gpt-4o', 'gpt-4o', ?, 0, ?)`,
			id, evHash, tsMS, tokens, tsMS)
		var keyArg any
		if state == "mapped" {
			keyArg = keyID
		}
		f.exec(`insert into gateway_usage_identity_projection_v1
			(usage_event_id, event_hash, evidence_timestamp_ms, api_key_state, api_key_id, api_key_source_hash, credential_state, schema_version, projected_at_ms)
			values (?, ?, ?, ?, ?, ?, 'unknown', 1, ?)`,
			id, evHash, tsMS, state, keyArg, srcHash, tsMS+1)
	}

	// Event 1: earlier stale row at ts=1000 (before first mapped row at ts=2000).
	// Event 2: first mapped row at ts=2000 (50 tokens).
	// Event 3: post-retirement stale row at ts=3000 (500 tokens, inside [2000, 12000)).
	// Event 4: later mapped row at ts=5000 (75 tokens).
	seedEvent(1, "iso-ev-1", 1000, 100, "stale", "", sourceHash)
	seedEvent(2, "iso-ev-2", 2000, 50, "mapped", keyA, sourceHash)
	seedEvent(3, "iso-ev-3", 3000, 500, "stale", "", sourceHash)
	seedEvent(4, "iso-ev-4", 5000, 75, "mapped", keyA, sourceHash)

	res := f.evaluate(4, 6000)
	if res.Status != StatusEvaluated || len(res.Events) != 2 {
		t.Fatalf("evaluate(4) = %+v, want 2 evaluated events", res)
	}

	byRule := make(map[resourcepolicy.RuleID]gatewaydecision.QuotaDecisionEvent, 2)
	for _, ev := range res.Events {
		byRule[ev.RuleID] = ev
	}
	evAll := byRule[rAll]
	evModel := byRule[rModel]
	for name, ev := range map[string]gatewaydecision.QuotaDecisionEvent{"model_less": evAll, "model_scoped": evModel} {
		if ev.Outcome != gatewaydecision.OutcomeWithinLimit {
			t.Fatalf("%s outcome = %s (%s), want within_limit", name, ev.Outcome, ev.ReasonCode)
		}
		if ev.WindowStartMS == nil || *ev.WindowStartMS != 2000 || ev.WindowEndMS == nil || *ev.WindowEndMS != 12000 {
			t.Fatalf("%s window = (%v, %v), want (2000, 12000) anchored at ts=2000 rather than ts=5000", name, ev.WindowStartMS, ev.WindowEndMS)
		}
		if ev.ObservedValue == nil || *ev.ObservedValue != 125 {
			t.Fatalf("%s observed = %v, want 125 (mapped-only 50+75, ignoring stale rows)", name, ev.ObservedValue)
		}
	}
}
