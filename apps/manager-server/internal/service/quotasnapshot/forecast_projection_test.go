package quotasnapshot

import (
	"context"
	"fmt"
	"testing"
)

const projectionTestBase = quotaLifecycleBaseMS
const projectionTestHour = quotaLifecycleHourMS

func writeProjectionObservation(t *testing.T, service *Service, account QueryAccount, id, kind, scope, source, accuracy string, at, start, duration int64, used *float64) {
	t.Helper()
	end := start + duration*1000
	window := WindowInput{
		ProviderWindowID: id, WindowKind: kind, WindowMode: "fixed", ModelScopeKind: "all", Source: source,
		SourceObservationID: fmt.Sprintf("projection-%d-%v", at, used), ObservedAtMS: at,
		BoundaryAccuracy: accuracy, UsedPercent: used,
	}
	if scope != "" {
		window.ModelScopeKind, window.ModelScopeKey = "family", scope
	}
	if start != 0 {
		window.CycleStartMS, window.CycleEndMS, window.DurationSeconds = &start, &end, &duration
	}
	if _, err := service.Write(context.Background(), WriteRequest{Entries: []WriteEntry{{
		Provider: account.Provider, Account: account.Account, Windows: []WindowInput{window},
	}}}); err != nil {
		t.Fatalf("write quota at %d: %v", at, err)
	}
}

func queryProjection(t *testing.T, s *Service, account QueryAccount, now int64, id string) Window {
	t.Helper()
	res, err := s.Query(context.Background(), QueryRequest{Accounts: []QueryAccount{account}, NowMS: now})
	if err != nil || len(res.Items) != 1 {
		t.Fatalf("query quota: %+v, %v", res, err)
	}
	for _, window := range res.Items[0].Windows {
		if window.ProviderWindowID == id {
			return window
		}
	}
	t.Fatalf("window %q not found: %+v", id, res.Items[0].Windows)
	return Window{}
}

func projectionTestAccount(provider string) QueryAccount {
	return QueryAccount{RowKey: provider, Provider: provider, Account: AccountTarget{
		AuthFileSnapshot: provider + "-forecast.json", AuthProviderSnapshot: provider,
		AuthIndex: "forecast-" + provider, AccountSnapshot: "forecast@example.com",
	}}
}

func TestQuotaProjectionPHXRefillSurvivesCorrectionAndMultipleRefills(t *testing.T) {
	const duration = int64(5 * 60 * 60)
	const end = projectionTestBase + duration*1000
	const id = "five-hour"
	s := newQuotaSnapshotTestService(t, end+projectionTestHour)
	a := projectionTestAccount("claude")
	baselineAt := projectionTestBase + 2*projectionTestHour
	for i, used := range []float64{68.2834, 0.4091, 19.95, 19.8467, 21.1079} {
		at := projectionTestBase + projectionTestHour + int64(i)*projectionTestHour/2
		if i == 1 {
			baselineAt = at
		}
		start := projectionTestBase
		source := "response_header"
		if i == 2 {
			start += 350 // same period: API exposes the milliseconds omitted by headers
			source = "api_query"
		}
		writeProjectionObservation(t, s, a, id, "five_hour", "", source, "derived", at, start, duration, &used)
		w := queryProjection(t, s, a, at, id)
		if i == 0 {
			if seg := w.ForecastSegment; seg == nil || seg.TransitionKind != "scheduled" || !seg.Eligible || seg.BaselineUsedPercent != 0 || seg.BaselineObservedAtMS != projectionTestBase {
				t.Fatalf("scheduled P0: %+v", seg)
			}
			continue
		}
		c, f := w.AccountingCycle, w.ForecastSegment
		if c == nil || !c.Complete || c.StartMS != projectionTestBase || c.RefillCount != 1 || c.LastRefillAtMS == nil || *c.LastRefillAtMS != baselineAt || c.PreviousStartMS != nil {
			t.Fatalf("sample %d accounting: %+v", i, c)
		}
		if f == nil || f.TransitionKind != "quota_refill" || f.StartMS != baselineAt || f.BaselineObservedAtMS != baselineAt || f.BaselineUsedPercent != 0.4091 || f.ObservedAtMS != at || f.UsedPercent != used || f.Eligible != (i >= 2) {
			t.Fatalf("sample %d forecast: %+v", i, f)
		}
		if w.PreviousCycle == nil || w.PreviousCycle.EndReason != "early_reset" {
			t.Fatalf("legacy reset split was not preserved: %+v", w.PreviousCycle)
		}
	}
	secondRefillAt := projectionTestBase + 7*projectionTestHour/2
	writeProjectionObservation(t, s, a, id, "five_hour", "", "api_query", "derived", secondRefillAt, projectionTestBase, duration, float64Pointer(10))
	writeProjectionObservation(t, s, a, id, "five_hour", "", "response_header", "derived", secondRefillAt+1000, projectionTestBase, duration, float64Pointer(10.9))
	w := queryProjection(t, s, a, secondRefillAt+1000, id)
	if c, f := w.AccountingCycle, w.ForecastSegment; c == nil || c.RefillCount != 2 || f == nil || f.Eligible || f.BaselineObservedAtMS != secondRefillAt || f.BaselineUsedPercent != 10 {
		t.Fatalf("second refill still below 1pp: accounting=%+v forecast=%+v", c, f)
	}
	writeProjectionObservation(t, s, a, id, "five_hour", "", "response_header", "derived", secondRefillAt+2000, projectionTestBase, duration, float64Pointer(11))
	if f := queryProjection(t, s, a, secondRefillAt+2000, id).ForecastSegment; f == nil || !f.Eligible {
		t.Fatalf("second refill reached 1pp: %+v", f)
	}
	writeProjectionObservation(t, s, a, id, "five_hour", "", "api_query", "derived", end+1000, end, duration, float64Pointer(0.5))
	w = queryProjection(t, s, a, end+1000, id)
	if c, f := w.AccountingCycle, w.ForecastSegment; c == nil || c.StartMS != end || c.RefillCount != 0 || c.PreviousStartMS != nil || c.PreviousEndMS != nil || f == nil || f.TransitionKind != "scheduled" {
		t.Fatalf("refilled period must not be a prior fallback: accounting=%+v forecast=%+v", c, f)
	}
}

func TestQuotaProjectionAntigravityPartialDropUnknownAndRecovery(t *testing.T) {
	const duration = int64(7 * 24 * 60 * 60)
	const id = "gemini-models:gemini-models-weekly"
	s := newQuotaSnapshotTestService(t, projectionTestBase+7*24*projectionTestHour)
	a := projectionTestAccount("antigravity")
	write := func(hours int64, accuracy string, start int64, used float64) {
		t.Helper()
		writeProjectionObservation(t, s, a, id, "weekly", "gemini", "api_query", accuracy, projectionTestBase+hours*projectionTestHour, start, duration, &used)
	}
	write(8, "exact", projectionTestBase, 15)
	write(16, "exact", projectionTestBase, 9)
	w := queryProjection(t, s, a, projectionTestBase+16*projectionTestHour, id)
	if c, f := w.AccountingCycle, w.ForecastSegment; c == nil || c.RefillCount != 1 || f == nil || f.Eligible || f.BaselineUsedPercent != 9 {
		t.Fatalf("confirmed partial refill: accounting=%+v forecast=%+v", c, f)
	}
	write(24, "unknown", 0, 2) // rc4 copies active geometry into this persisted row
	w = queryProjection(t, s, a, projectionTestBase+24*projectionTestHour, id)
	if c, f := w.AccountingCycle, w.ForecastSegment; c == nil || c.Complete || c.RefillCount != 1 || f == nil || f.Eligible || f.TransitionKind != "counter_discontinuity" {
		t.Fatalf("inherited timing must not prove a refill: accounting=%+v forecast=%+v", c, f)
	}
	write(32, "exact", projectionTestBase, 3)
	write(40, "exact", projectionTestBase, 5)
	w = queryProjection(t, s, a, projectionTestBase+40*projectionTestHour, id)
	if c, f := w.AccountingCycle, w.ForecastSegment; c == nil || !c.Complete || f == nil || !f.Eligible || f.BaselineUsedPercent != 3 || f.BaselineObservedAtMS != projectionTestBase+32*projectionTestHour {
		t.Fatalf("stable timing should restore the continuous accounting range and a fresh segment: accounting=%+v forecast=%+v", c, f)
	}
}

func TestQuotaProjectionCodexHeaderStartJitterAndIdle(t *testing.T) {
	const duration = codexFiveHourSeconds
	const oldEnd = projectionTestBase + duration*1000
	const scheduledStart = oldEnd + 61_155
	const requestAt = scheduledStart - 1155
	s := newQuotaSnapshotTestService(t, scheduledStart+projectionTestHour)
	a := QueryAccount{RowKey: "codex", Provider: "codex", Account: quotaSnapshotTestAccount()}
	writeCodexFiveHourHeader(t, s, projectionTestBase+60_000, projectionTestBase, 80, nil)
	writeCodexInspectionWindows(t, s, oldEnd+30_000, codexInspectionWindow("five-hour", oldEnd+30_000, duration, 0, nil))
	idle := queryProjection(t, s, a, oldEnd+30_000, "five-hour")
	if idle.AccountingCycle != nil || idle.ForecastSegment == nil || idle.ForecastSegment.Eligible || idle.ForecastSegment.TransitionKind != "provisional" {
		t.Fatalf("idle zero is not an anchor: accounting=%+v forecast=%+v", idle.AccountingCycle, idle.ForecastSegment)
	}
	writeCodexFiveHourHeader(t, s, requestAt, scheduledStart, 0, nil)
	writeCodexFiveHourHeader(t, s, requestAt+120_000, scheduledStart, 4, nil)
	w := queryProjection(t, s, a, requestAt+120_000, "five-hour")
	if c, f := w.AccountingCycle, w.ForecastSegment; c == nil || !c.Complete || c.StartMS != requestAt || c.EndMS != scheduledStart+duration*1000 || f == nil || !f.Eligible || f.TransitionKind != "scheduled" || f.BaselineObservedAtMS != requestAt || f.BaselineUsedPercent != 0 {
		t.Fatalf("trusted Codex request starts 1155ms before scheduled start: accounting=%+v forecast=%+v", c, f)
	}
}

func TestQuotaProjectionConflictingLateObservationAndClockSeparation(t *testing.T) {
	const duration = int64(5 * 60 * 60)
	const id = "five-hour"
	s := newQuotaSnapshotTestService(t, projectionTestBase+4*projectionTestHour)
	a := projectionTestAccount("claude")
	at := projectionTestBase + projectionTestHour
	writeProjectionObservation(t, s, a, id, "five_hour", "", "api_query", "derived", at, projectionTestBase, duration, float64Pointer(20))
	writeProjectionObservation(t, s, a, id, "five_hour", "", "response_header", "derived", at, projectionTestBase, duration, float64Pointer(3))
	w := queryProjection(t, s, a, at, id)
	if c, f := w.AccountingCycle, w.ForecastSegment; c == nil || c.Complete || c.RefillCount != 0 || f == nil || f.Eligible || f.UsedPercent != 20 {
		t.Fatalf("same timestamp supplied no chronological drop: accounting=%+v forecast=%+v", c, f)
	}
	writeProjectionObservation(t, s, a, id, "five_hour", "", "api_query", "derived", at+1000, projectionTestBase, duration, float64Pointer(21))
	writeProjectionObservation(t, s, a, id, "five_hour", "", "api_query", "derived", at+2000, projectionTestBase, duration, float64Pointer(23))
	writeProjectionObservation(t, s, a, id, "five_hour", "", "response_header", "derived", at+3000, projectionTestBase, duration, nil)
	w = queryProjection(t, s, a, at+3000, id)
	if f := w.ForecastSegment; w.ObservedAtMS != at+3000 || w.FieldSources["quota"].ObservedAtMS != at+2000 || f == nil || !f.Eligible || f.ObservedAtMS != at+2000 || f.BaselineObservedAtMS != at+1000 || f.UsedPercent != 23 {
		t.Fatalf("forecast must follow the selected quota source, not boundary freshness: window=%+v forecast=%+v", w, f)
	}
}

func TestQuotaProjectionPriorRequiresFullContiguousUnrefilledPeriod(t *testing.T) {
	const duration = int64(5 * 60 * 60)
	const id = "five-hour"
	for _, tc := range []struct {
		name     string
		shift    int64
		kind     string
		previous bool
	}{
		{"intact", duration * 1000, "scheduled", true},
		{"early reset", 2 * projectionTestHour, "early_reset", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newQuotaSnapshotTestService(t, projectionTestBase+8*projectionTestHour)
			a := projectionTestAccount("claude")
			writeProjectionObservation(t, s, a, id, "five_hour", "", "api_query", "derived", projectionTestBase+projectionTestHour, projectionTestBase, duration, float64Pointer(80))
			start := projectionTestBase + tc.shift
			at := start + 1000
			writeProjectionObservation(t, s, a, id, "five_hour", "", "api_query", "derived", at, start, duration, float64Pointer(1))
			w := queryProjection(t, s, a, at, id)
			c, f := w.AccountingCycle, w.ForecastSegment
			if c == nil || !c.Complete || c.RefillCount != 0 || f == nil || f.TransitionKind != tc.kind || (c.PreviousStartMS != nil) != tc.previous {
				t.Fatalf("accounting=%+v forecast=%+v", c, f)
			}
			if tc.previous && (c.PreviousEndMS == nil || *c.PreviousEndMS != start || *c.PreviousStartMS != projectionTestBase) {
				t.Fatalf("wrong prior bounds: %+v", c)
			}
			if !tc.previous {
				if f.Eligible || f.BaselineUsedPercent != 1 || f.BaselineObservedAtMS != at {
					t.Fatalf("nonzero detection is a baseline, not a forecast: %+v", f)
				}
				writeProjectionObservation(t, s, a, id, "five_hour", "", "api_query", "derived", at+60000, start, duration, float64Pointer(3))
				f = queryProjection(t, s, a, at+60000, id).ForecastSegment
				if f == nil || !f.Eligible || f.BaselineUsedPercent != 1 || f.UsedPercent != 3 || f.BaselineObservedAtMS != at {
					t.Fatalf("expected two measured percentage points: %+v", f)
				}
			}
		})
	}
}

func TestQuotaProjectionTruncatedCycleChainDoesNotPublishCompleteAccounting(t *testing.T) {
	const duration = int64(5 * 60 * 60)
	const id = "five-hour"
	s := newQuotaSnapshotTestService(t, projectionTestBase+4*projectionTestHour)
	a := projectionTestAccount("claude")
	for i := int64(0); i < 26; i++ {
		at := projectionTestBase + projectionTestHour + i*60_000
		used := 80.0
		if i%2 != 0 {
			used = 0.5
		}
		writeProjectionObservation(t, s, a, id, "five_hour", "", "api_query", "derived", at, projectionTestBase, duration, &used)
	}
	w := queryProjection(t, s, a, projectionTestBase+projectionTestHour+25*60_000, id)
	if c, f := w.AccountingCycle, w.ForecastSegment; c == nil || c.Complete || c.PreviousStartMS != nil || f == nil || f.Eligible {
		t.Fatalf("truncated chain must not grant fallback or use the last drop alone: accounting=%+v forecast=%+v", c, f)
	}
}

func TestQuotaProjectionBusyClaudeWeek(t *testing.T) {
	const duration = int64(7 * 24 * 3600)
	s := newQuotaSnapshotTestService(t, projectionTestBase+duration*1000)
	a := projectionTestAccount("claude")
	for i := int64(1); i <= 1025; i++ {
		writeProjectionObservation(t, s, a, "seven-day", "weekly", "", "response_header", "derived", projectionTestBase+i*60000, projectionTestBase, duration, float64Pointer(float64(i)/100))
	}
	w := queryProjection(t, s, a, projectionTestBase+1025*60000, "seven-day")
	if c, f := w.AccountingCycle, w.ForecastSegment; c == nil || !c.Complete || c.StartMS != projectionTestBase || f == nil || !f.Eligible || f.UsedPercent != 10.25 {
		t.Fatalf("busy week lost its opening evidence: %+v %+v", c, f)
	}
}

func TestQuotaProjectionKeepsFirstRealClaudeReadingAfterLateDrop(t *testing.T) {
	const duration = int64(7 * 24 * 3600)
	s := newQuotaSnapshotTestService(t, projectionTestBase+duration*1000)
	a := projectionTestAccount("claude")
	for _, reading := range []struct{ minute, used int64 }{{1, 30}, {3, 31}, {4, 33}, {2, 10}, {5, 34}} {
		writeProjectionObservation(t, s, a, "seven-day", "weekly", "", "response_header", "derived", projectionTestBase+reading.minute*60000, projectionTestBase, duration, float64Pointer(float64(reading.used)))
		if reading.minute != 2 && reading.minute != 5 {
			continue
		}
		w := queryProjection(t, s, a, projectionTestBase+5*60000, "seven-day")
		c, f := w.AccountingCycle, w.ForecastSegment
		if c == nil || !c.Complete || c.RefillCount != 0 || f == nil || !f.Eligible || f.BaselineUsedPercent != 31 || f.BaselineObservedAtMS != projectionTestBase+3*60000 {
			t.Fatalf("after minute %d: lost post-guard baseline: %+v %+v", reading.minute, c, f)
		}
	}
}
