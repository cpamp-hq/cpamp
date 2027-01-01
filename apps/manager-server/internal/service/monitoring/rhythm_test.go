package monitoring

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/store"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usage"
)

func TestAnalyticsRhythmYearGrid(t *testing.T) {
	st, db := openMonitoringTestStoreWithSQL(t)
	ctx := t.Context()

	day1 := time.Date(2026, 6, 10, 10, 0, 0, 0, time.UTC).UnixMilli()
	day2 := time.Date(2026, 12, 15, 18, 0, 0, 0, time.UTC).UnixMilli()
	fromMS := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	toMS := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	// Insert two events ~6 months apart across two credentials and models.
	for _, ev := range []usage.Event{
		{
			EventHash:        "1111111111111111111111111111111111111111111111111111111111111111",
			TimestampMS:      day1,
			RequestID:        "yr-1",
			Model:            "claude-sonnet-4-5",
			Provider:         "anthropic",
			APIKeyHash:       sessionFixtureKeyA,
			AuthFileSnapshot: "acct-a",
			TotalTokens:      1000,
			InputTokens:      700,
			OutputTokens:     300,
			LatencyMS:        new(int64(1200)),
			Failed:           false,
		},
		{
			EventHash:        "2222222222222222222222222222222222222222222222222222222222222222",
			TimestampMS:      day2,
			RequestID:        "yr-2",
			Model:            "claude-sonnet-4-5",
			Provider:         "anthropic",
			APIKeyHash:       sessionFixtureKeyB,
			AuthFileSnapshot: "acct-b",
			TotalTokens:      500,
			InputTokens:      300,
			OutputTokens:     200,
			LatencyMS:        new(int64(800)),
			Failed:           true,
		},
	} {
		if _, err := st.UsageEvents.InsertBatch(ctx, []usage.Event{ev}); err != nil {
			t.Fatalf("insert event: %v", err)
		}
	}

	svc := New(st)

	// Before cube catch-up, year_grid must degrade cleanly instead of scanning 365d raw rows.
	notReady, err := svc.AnalyticsRhythm(ctx, AnalyticsRhythmRequest{
		Mode:     rhythmModeYearGrid,
		FromMS:   fromMS,
		ToMS:     toMS,
		Timezone: "UTC",
	})
	if err != nil {
		t.Fatal(err)
	}
	if notReady.DegradedReason != "cube_not_ready" || len(notReady.Days) != 0 {
		t.Fatalf("expected cube_not_ready degradation, got %+v", notReady)
	}

	// Event-only filters degrade explicitly without scanning raw rows.
	unsupported, err := svc.AnalyticsRhythm(ctx, AnalyticsRhythmRequest{
		Mode:     rhythmModeYearGrid,
		FromMS:   fromMS,
		ToMS:     toMS,
		Timezone: "UTC",
		Filters:  &Filters{ClientCategories: []string{"claude_code"}, MinLatencyMS: 500},
	})
	if err != nil {
		t.Fatal(err)
	}
	if unsupported.DegradedReason != "unsupported_event_filters" || len(unsupported.UnsupportedFilters) != 2 {
		t.Fatalf("expected unsupported_event_filters, got %+v", unsupported)
	}

	// Catch up usage cube so year_grid reads pre-aggregated daily summaries from cube.
	if _, err := st.UsageCube.CatchUp(ctx, 1000, time.Now().UnixMilli()); err != nil {
		t.Fatalf("cube catchup: %v", err)
	}

	res, err := svc.AnalyticsRhythm(ctx, AnalyticsRhythmRequest{
		Mode:     rhythmModeYearGrid,
		FromMS:   fromMS,
		ToMS:     toMS,
		Timezone: "UTC",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.DegradedReason != "" || len(res.Days) != 2 {
		t.Fatalf("expected 2 daily buckets, got %+v", res)
	}
	if res.Days[0].Calls != 1 || res.Days[0].FailedCalls != 0 || res.Days[0].TotalTokens != 1000 {
		t.Fatalf("unexpected day[0]: %+v", res.Days[0])
	}
	if res.Days[1].Calls != 1 || res.Days[1].FailedCalls != 1 || res.Days[1].TotalTokens != 500 {
		t.Fatalf("unexpected day[1]: %+v", res.Days[1])
	}
	if res.FirstStoredMS == nil || *res.FirstStoredMS != day1 {
		t.Fatalf("unexpected first_stored_ms: %v", res.FirstStoredMS)
	}

	// Filtering by key narrows cube summary cleanly.
	filtered, err := svc.AnalyticsRhythm(ctx, AnalyticsRhythmRequest{
		Mode:     rhythmModeYearGrid,
		FromMS:   fromMS,
		ToMS:     toMS,
		Timezone: "UTC",
		Filters:  &Filters{APIKeyHashes: []string{sessionFixtureKeyA}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(filtered.Days) != 1 || filtered.Days[0].TotalTokens != 1000 {
		t.Fatalf("unexpected filtered year grid: %+v", filtered.Days)
	}

	// Non-hour-aligned edges are rejected on whole-hour timezones.
	if _, err := svc.AnalyticsRhythm(ctx, AnalyticsRhythmRequest{
		Mode:     rhythmModeYearGrid,
		FromMS:   fromMS,
		ToMS:     toMS - 1_000,
		Timezone: "UTC",
	}); !errors.Is(err, ErrSessionRequest) {
		t.Fatalf("unaligned UTC window err = %v, want ErrSessionRequest", err)
	}

	// Sub-hour offset timezones (e.g., Asia/Kolkata UTC+05:30) degrade explicitly instead of misattributing civil days.
	kolkata, err := svc.AnalyticsRhythm(ctx, AnalyticsRhythmRequest{
		Mode:     rhythmModeYearGrid,
		FromMS:   fromMS,
		ToMS:     toMS,
		Timezone: "Asia/Kolkata",
	})
	if err != nil {
		t.Fatal(err)
	}
	if kolkata.DegradedReason != "unsupported_timezone_offset" || len(kolkata.Days) != 0 {
		t.Fatalf("expected unsupported_timezone_offset for Asia/Kolkata, got %+v", kolkata)
	}
	_ = db
}

func TestAnalyticsRhythmYearGridCubeParity(t *testing.T) {
	st, _ := openMonitoringTestStoreWithSQL(t)
	ctx := t.Context()
	if _, err := st.ModelPrices.UpsertSynced(ctx, map[string]store.ModelPrice{
		"gpt-parity": {
			Prompt:     10,
			Completion: 20,
			Cache:      2,
		},
	}); err != nil {
		t.Fatalf("upsert price: %v", err)
	}
	// Two rows in the same UTC hour across different providers/keys with non-linear included-cache
	// clamp shapes (50 input / 100 cached + 100 input / 0 cached) plus legacy cached_tokens & stream_reasoning_tokens.
	ts := time.Date(2026, 3, 8, 10, 0, 0, 0, time.UTC).UnixMilli() // America/New_York DST spring-forward day!
	events := []usage.Event{
		{
			EventHash:       "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			TimestampMS:     ts,
			RequestID:       "p-1",
			Model:           "gpt-parity",
			Provider:        "openai",
			APIKeyHash:      sessionFixtureKeyA,
			InputTokens:     50,
			CachedTokens:    100,
			OutputTokens:    40,
			ReasoningTokens: 15,
			TotalTokens:     105,
			Stream:          new(true),
			LatencyMS:       new(int64(1000)),
			TTFTMS:          new(int64(200)),
		},
		{
			EventHash:       "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			TimestampMS:     ts + 60_000,
			RequestID:       "p-2",
			Model:           "gpt-parity",
			Provider:        "openai",
			APIKeyHash:      sessionFixtureKeyB,
			InputTokens:     100,
			CachedTokens:    0,
			OutputTokens:    60,
			ReasoningTokens: 5,
			TotalTokens:     165,
			Stream:          new(true),
			LatencyMS:       new(int64(1200)),
			TTFTMS:          new(int64(300)),
		},
	}
	if _, err := st.UsageEvents.InsertBatch(ctx, events); err != nil {
		t.Fatalf("insert parity events: %v", err)
	}
	if _, err := st.UsageCube.CatchUp(ctx, 1000, time.Now().UnixMilli()); err != nil {
		t.Fatalf("cube catchup: %v", err)
	}

	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	fromMS := time.Date(2026, 3, 8, 0, 0, 0, 0, loc).UnixMilli()
	toMS := time.Date(2026, 3, 9, 0, 0, 0, 0, loc).UnixMilli()

	svc := New(st)
	cubeRes, err := svc.AnalyticsCube(ctx, AnalyticsCubeRequest{
		FromMS:      fromMS,
		ToMS:        toMS,
		Granularity: "day",
		Timezone:    "America/New_York",
	})
	if err != nil {
		t.Fatal(err)
	}
	rhythmRes, err := svc.AnalyticsRhythm(ctx, AnalyticsRhythmRequest{
		Mode:     rhythmModeYearGrid,
		FromMS:   fromMS,
		ToMS:     toMS,
		Timezone: "America/New_York",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rhythmRes.Days) != 1 || len(cubeRes.Rows) == 0 {
		t.Fatalf("unexpected parity results: rhythm=%+v cube=%+v", rhythmRes.Days, cubeRes.Rows)
	}
	var cubeCost float64
	var cubeCacheRead, cubeStreamOut int64
	for _, row := range cubeRes.Rows {
		cubeCost += row[15].(float64)
		cubeCacheRead += row[11].(int64)
		cubeStreamOut += row[22].(int64)
	}
	day := rhythmRes.Days[0]
	if diff := day.CostUSD - cubeCost; diff < -1e-12 || diff > 1e-12 {
		t.Fatalf("cost mismatch: rhythm=%.12f cube=%.12f", day.CostUSD, cubeCost)
	}
	if day.CacheReadTokens != cubeCacheRead || cubeCacheRead != 100 {
		t.Fatalf("cache_read mismatch: rhythm=%d cube=%d (want 100)", day.CacheReadTokens, cubeCacheRead)
	}
	if day.StreamOutputTokens != cubeStreamOut || cubeStreamOut != 100 {
		t.Fatalf("stream_output mismatch: rhythm=%d cube=%d (want 100)", day.StreamOutputTokens, cubeStreamOut)
	}
}

func TestAnalyticsRhythmYearGridMidnightDSTGap(t *testing.T) {
	// America/Santiago 2025-09-07 skips local 00:00 -> 01:00 (DST spring-forward at midnight).
	// Sep 6 and Sep 7 traffic must stay on their distinct civil dates with valid DayMS starts.
	loc, err := time.LoadLocation("America/Santiago")
	if err != nil {
		t.Skipf("timezone America/Santiago unavailable: %v", err)
	}
	st, _ := openMonitoringTestStoreWithSQL(t)
	ctx := t.Context()

	sep6Start := rhythmCivilDayStartMS(2025, 9, 6, loc)
	sep7Start := rhythmCivilDayStartMS(2025, 9, 7, loc)
	sep8Start := rhythmCivilDayStartMS(2025, 9, 8, loc)
	if time.UnixMilli(sep7Start).In(loc).Format("2006-01-02") != "2025-09-07" {
		t.Fatalf("sep7Start landed on wrong date: %v", time.UnixMilli(sep7Start).In(loc))
	}
	if sep7Start-sep6Start != 24*3_600_000 || sep8Start-sep7Start != 23*3_600_000 {
		t.Fatalf("unexpected DST day spans: sep6=%dh sep7=%dh", (sep7Start-sep6Start)/3_600_000, (sep8Start-sep7Start)/3_600_000)
	}

	events := []usage.Event{
		{
			EventHash:   "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc",
			TimestampMS: sep6Start + 10*3_600_000,
			RequestID:   "santiago-sep6",
			Model:       "claude-sonnet-4-5",
			Provider:    "anthropic",
			APIKeyHash:  sessionFixtureKeyA,
			TotalTokens: 111,
		},
		{
			EventHash:   "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd",
			TimestampMS: sep7Start + 2*3_600_000,
			RequestID:   "santiago-sep7",
			Model:       "claude-sonnet-4-5",
			Provider:    "anthropic",
			APIKeyHash:  sessionFixtureKeyA,
			TotalTokens: 222,
		},
	}
	if _, err := st.UsageEvents.InsertBatch(ctx, events); err != nil {
		t.Fatalf("insert santiago events: %v", err)
	}
	if _, err := st.UsageCube.CatchUp(ctx, 1000, time.Now().UnixMilli()); err != nil {
		t.Fatalf("cube catchup: %v", err)
	}

	svc := New(st)
	res, err := svc.AnalyticsRhythm(ctx, AnalyticsRhythmRequest{
		Mode:     rhythmModeYearGrid,
		FromMS:   sep6Start,
		ToMS:     sep8Start,
		Timezone: "America/Santiago",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Days) != 2 {
		t.Fatalf("expected 2 distinct civil days, got %+v", res.Days)
	}
	if res.Days[0].DateKey != "2025-09-06" || res.Days[0].DayMS != sep6Start || res.Days[0].TotalTokens != 111 {
		t.Fatalf("unexpected sep6 bucket: %+v", res.Days[0])
	}
	if res.Days[1].DateKey != "2025-09-07" || res.Days[1].DayMS != sep7Start || res.Days[1].TotalTokens != 222 {
		t.Fatalf("unexpected sep7 bucket: %+v", res.Days[1])
	}
}

func TestAnalyticsRhythmYearGridNeverScansRawEventsWhenTimestampIndexesDeferred(t *testing.T) {
	st, db := openMonitoringTestStoreWithSQL(t)
	ctx := t.Context()
	ts := time.Date(2026, 6, 10, 10, 0, 0, 0, time.UTC).UnixMilli()
	if _, err := st.UsageEvents.InsertBatch(ctx, []usage.Event{{
		EventHash:   "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
		TimestampMS: ts,
		RequestID:   "deferred-1",
		Model:       "claude-sonnet-4-5",
		Provider:    "anthropic",
		APIKeyHash:  sessionFixtureKeyA,
		TotalTokens: 100,
	}}); err != nil {
		t.Fatalf("insert event: %v", err)
	}
	// Drop all raw usage_events timestamp indexes to emulate deferred index startup on a populated DB.
	rows, err := db.QueryContext(ctx, `select name from sqlite_master where type='index' and tbl_name='usage_events' and name not like 'sqlite_%'`)
	if err != nil {
		t.Fatal(err)
	}
	var idxNames []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		idxNames = append(idxNames, name)
	}
	rows.Close()
	for _, name := range idxNames {
		if _, err := db.ExecContext(ctx, `drop index if exists `+name); err != nil {
			t.Fatalf("drop index %s: %v", name, err)
		}
	}

	svc := New(st)
	fromMS := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	toMS := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	// Degraded cube_not_ready path must return nil FirstStoredMS (from aggregate metadata only), never scanning usage_events.
	notReady, err := svc.AnalyticsRhythm(ctx, AnalyticsRhythmRequest{
		Mode:     rhythmModeYearGrid,
		FromMS:   fromMS,
		ToMS:     toMS,
		Timezone: "UTC",
	})
	if err != nil {
		t.Fatal(err)
	}
	if notReady.DegradedReason != "cube_not_ready" || notReady.FirstStoredMS != nil {
		t.Fatalf("expected cube_not_ready with nil aggregate-only FirstStoredMS, got %+v", notReady)
	}
}

func TestAnalyticsRhythmActiveSessions(t *testing.T) {
	st, db := openMonitoringTestStoreWithSQL(t)
	ctx := t.Context()

	// Hour 0: Key A root + child (1 unique root session), Key B same session ID (separate root -> total 2), plus 1 unattributed.
	// Hour 1: Key A child only (parent in Hour 0 -> still resolves to Key A root -> 1 active session in Hour 1).
	for _, ev := range []sessionFixtureEvent{
		{id: "h0-a-root", key: sessionFixtureKeyA, session: "shared-id", at: 1_000},
		{id: "h0-a-child", key: sessionFixtureKeyA, session: "child-1", parent: "shared-id", at: 2_000},
		{id: "h0-b-root", key: sessionFixtureKeyB, session: "shared-id", at: 3_000},
		{id: "h0-unattr", key: sessionFixtureKeyA, session: "", at: 4_000},
		{id: "h1-a-child", key: sessionFixtureKeyA, session: "child-2", parent: "shared-id", at: 3_605_000},
	} {
		insertSessionFixtureEvent(t, db, ev)
	}

	svc := New(st)
	hourRes, err := svc.AnalyticsRhythm(ctx, AnalyticsRhythmRequest{
		Mode:        rhythmModeActiveSessions,
		FromMS:      sessionFixtureMS,
		ToMS:        sessionFixtureMS + 7_200_000,
		Granularity: "hour",
		Timezone:    "UTC",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(hourRes.SessionBuckets) != 2 {
		t.Fatalf("expected 2 hourly session buckets, got %+v", hourRes.SessionBuckets)
	}
	if hourRes.SessionBuckets[0].ActiveSessions != 2 || hourRes.SessionBuckets[0].AttributedRequests != 3 {
		t.Fatalf("hour 0 unexpected: %+v", hourRes.SessionBuckets[0])
	}
	if hourRes.SessionBuckets[1].ActiveSessions != 1 || hourRes.SessionBuckets[1].AttributedRequests != 1 {
		t.Fatalf("hour 1 unexpected: %+v", hourRes.SessionBuckets[1])
	}
	if hourRes.SessionCoverage == nil ||
		hourRes.SessionCoverage.RetainedRequests != 5 ||
		hourRes.SessionCoverage.AttributedRequests != 4 ||
		hourRes.SessionCoverage.UnattributedRequests != 1 {
		t.Fatalf("unexpected coverage: %+v", hourRes.SessionCoverage)
	}

	// Same window at day granularity deduplicates Key A across both hours into 2 total daily roots (Key A + Key B).
	dayRes, err := svc.AnalyticsRhythm(ctx, AnalyticsRhythmRequest{
		Mode:        rhythmModeActiveSessions,
		FromMS:      sessionFixtureMS,
		ToMS:        sessionFixtureMS + 7_200_000,
		Granularity: "day",
		Timezone:    "UTC",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(dayRes.SessionBuckets) != 1 || dayRes.SessionBuckets[0].ActiveSessions != 2 || dayRes.SessionBuckets[0].AttributedRequests != 4 {
		t.Fatalf("unexpected daily deduplicated sessions: %+v", dayRes.SessionBuckets)
	}

	// Invalid mode and granularity return ErrSessionRequest.
	if _, err := svc.AnalyticsRhythm(ctx, AnalyticsRhythmRequest{
		Mode: "invalid", FromMS: sessionFixtureMS, ToMS: sessionFixtureMS + 3_600_000,
	}); !errors.Is(err, ErrSessionRequest) {
		t.Fatalf("invalid mode err = %v, want ErrSessionRequest", err)
	}
	if _, err := svc.AnalyticsRhythm(ctx, AnalyticsRhythmRequest{
		Mode: rhythmModeActiveSessions, FromMS: sessionFixtureMS, ToMS: sessionFixtureMS + 3_600_000, Granularity: "week",
	}); !errors.Is(err, ErrSessionRequest) {
		t.Fatalf("invalid granularity err = %v, want ErrSessionRequest", err)
	}

	// Active-sessions rejects spans above 32 days immediately with ErrSessionQueryBudget so
	// annual windows never trigger a 365-day raw usage_events scan.
	if _, err := svc.AnalyticsRhythm(ctx, AnalyticsRhythmRequest{
		Mode:        rhythmModeActiveSessions,
		FromMS:      sessionFixtureMS,
		ToMS:        sessionFixtureMS + 365*86_400_000,
		Granularity: "day",
		Timezone:    "UTC",
	}); !errors.Is(err, ErrSessionQueryBudget) {
		t.Fatalf("365d active_sessions err = %v, want ErrSessionQueryBudget", err)
	}
}

func TestAnalyticsRhythmYearGridDeadlineAndFallBackDSTFold(t *testing.T) {
	st, db := openMonitoringTestStoreWithSQL(t)
	ctx := t.Context()

	// Expired deadline must return DeadlineExceeded across normal and degraded paths.
	svc := New(st)
	fromMS := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	toMS := time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC).UnixMilli()
	expiredCtx, cancelExpired := context.WithDeadline(ctx, time.Unix(1, 0))
	defer cancelExpired()
	for _, tc := range []struct {
		name string
		req  AnalyticsRhythmRequest
	}{
		{name: "normal", req: AnalyticsRhythmRequest{Mode: rhythmModeYearGrid, FromMS: fromMS, ToMS: toMS, Timezone: "America/New_York"}},
		{name: "subhour_tz", req: AnalyticsRhythmRequest{Mode: rhythmModeYearGrid, FromMS: fromMS, ToMS: toMS, Timezone: "Asia/Kolkata"}},
		{name: "unsupported_filter", req: AnalyticsRhythmRequest{Mode: rhythmModeYearGrid, FromMS: fromMS, ToMS: toMS, Timezone: "UTC", SearchQuery: "needle"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := svc.AnalyticsRhythm(expiredCtx, tc.req); got != nil || !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("expired ctx = (%+v, %v), want (nil, DeadlineExceeded)", got, err)
			}
		})
	}

	// Verify DST fall-back fold in America/New_York (2026-11-01 04:00Z, 05:00Z, 06:00Z)
	// plus next civil day (2026-11-02 05:00Z) keeps distinct day buckets with lastAcc caching.
	tsList := []int64{
		time.Date(2026, 11, 1, 4, 10, 0, 0, time.UTC).UnixMilli(),
		time.Date(2026, 11, 1, 5, 10, 0, 0, time.UTC).UnixMilli(),
		time.Date(2026, 11, 1, 5, 20, 0, 0, time.UTC).UnixMilli(),
		time.Date(2026, 11, 1, 6, 10, 0, 0, time.UTC).UnixMilli(),
		time.Date(2026, 11, 2, 5, 10, 0, 0, time.UTC).UnixMilli(),
	}
	for i, ts := range tsList {
		ev := usage.Event{
			EventHash:   fmt.Sprintf("%064x", i+1000),
			TimestampMS: ts,
			RequestID:   "dst-" + string(rune('a'+i)),
			Model:       "claude-sonnet-4-5",
			Provider:    "anthropic",
			APIKeyHash:  sessionFixtureKeyA,
			TotalTokens: 100,
			InputTokens: 60,
			OutputTokens: 40,
			CreatedAtMS: ts,
		}
		if _, err := st.UsageEvents.InsertBatch(ctx, []usage.Event{ev}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.UsageCube.CatchUp(ctx, 1000, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	_ = db
	resp, err := svc.AnalyticsRhythm(ctx, AnalyticsRhythmRequest{
		Mode:     rhythmModeYearGrid,
		FromMS:   fromMS,
		ToMS:     toMS,
		Timezone: "America/New_York",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Days) != 2 || resp.Days[0].DateKey != "2026-11-01" || resp.Days[0].Calls != 4 || resp.Days[1].DateKey != "2026-11-02" || resp.Days[1].Calls != 1 {
		t.Fatalf("unexpected DST fold days: %+v", resp.Days)
	}
}
