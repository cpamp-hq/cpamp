package monitoring

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	sqliterepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/store"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usage"
)

func TestAnalyticsFailureStatusCodeFilterCanonicalContractAndConsistency(t *testing.T) {
	ctx := context.Background()
	db := newMonitoringTestStore(t)
	baseMS := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC).UnixMilli()

	// Seed model price so cost & pricing completeness (#1668) are verified across filtered subsets.
	if err := db.SaveModelPrices(ctx, map[string]store.ModelPrice{
		"gpt-4o": {
			Prompt:     2.5,
			Completion: 10.0,
		},
		"free-model": {
			Prompt:              0,
			Completion:          0,
			PromptConfigured:    true,
			CompletionConfigured: true,
		},
	}); err != nil {
		t.Fatalf("SaveModelPrices: %v", err)
	}

	// Canonical 7-event sample from #584 contract:
	keyAlpha := testCanonicalHash("key-alpha")
	keyBeta := testCanonicalHash("key-beta")

	// 1. 200 success (normal)
	evOK1 := monitoringEvent("ok-200-1", baseMS+1000, "gpt-4o", "a1", "s1", false, 1000, 200, 0, 0, 1200, nil)
	evOK1.APIKeyHash = keyAlpha
	evOK1.LatencyMS = new(int64(100))

	// 2. 200 success carrying business/header 429 text (must NEVER be excluded by HTTP status filter!)
	evOK2 := monitoringEvent("ok-200-biz429", baseMS+2000, "gpt-4o", "a1", "s1", false, 1000, 200, 0, 0, 1200, nil)
	evOK2.APIKeyHash = keyAlpha
	evOK2.FailCode = "429"
	evOK2.HeaderErrorCode = "429"
	evOK2.LatencyMS = new(int64(120))

	// 3. 400 failure
	evFail400 := monitoringEvent("fail-400", baseMS+3000, "gpt-4o", "a1", "s1", true, 500, 0, 0, 0, 500, nil)
	evFail400.APIKeyHash = keyAlpha
	evFail400.FailStatusCode = 400
	evFail400.FailCode = "invalid_request"
	evFail400.LatencyMS = new(int64(200))

	// 4. 429 failure #1
	evFail429A := monitoringEvent("fail-429-a", baseMS+4000, "gpt-4o", "a1", "s1", true, 400, 0, 0, 0, 400, nil)
	evFail429A.APIKeyHash = keyAlpha
	evFail429A.FailStatusCode = 429
	evFail429A.FailCode = "rate_limit_exceeded"
	evFail429A.LatencyMS = new(int64(300))

	// 5. 429 failure #2 with mismatched business fail_code
	evFail429B := monitoringEvent("fail-429-b", baseMS+5000, "gpt-4o", "a2", "s2", true, 400, 0, 0, 0, 400, nil)
	evFail429B.APIKeyHash = keyBeta
	evFail429B.FailStatusCode = 429
	evFail429B.FailCode = "upstream_busy"
	evFail429B.LatencyMS = new(int64(350))

	// 6. 500 failure (carries fail_code='429' & header_error_code='429' to prove strict fail_status_code identity)
	evFail500 := monitoringEvent("fail-500", baseMS+6000, "gpt-4o", "a2", "s2", true, 600, 0, 0, 0, 600, nil)
	evFail500.APIKeyHash = keyBeta
	evFail500.FailStatusCode = 500
	evFail500.FailCode = "429"
	evFail500.HeaderErrorCode = "429"
	evFail500.LatencyMS = new(int64(400))

	// 7. Unknown status code (0 -> stored as NULL fail_status_code) failure
	evFailNull := monitoringEvent("fail-null", baseMS+7000, "gpt-4o", "a2", "s2", true, 300, 0, 0, 0, 300, nil)
	evFailNull.APIKeyHash = keyBeta
	evFailNull.FailStatusCode = 0
	evFailNull.FailCode = "network_timeout"
	evFailNull.LatencyMS = new(int64(500))

	events := []usage.Event{evOK1, evOK2, evFail400, evFail429A, evFail429B, evFail500, evFailNull}
	if _, err := db.UsageEvents.InsertBatch(ctx, events); err != nil {
		t.Fatalf("InsertBatch: %v", err)
	}

	// Catch up hourly rollups, monitoring daily rollups, and event projection so any
	// accidental rollup/projection bypass immediately surfaces as stale unfiltered counts!
	catchUpMonitoringHourlyRollup(t, ctx, db)
	for {
		res, err := db.CatchUpUsageMonitoringStats(ctx, 100, baseMS+20_000)
		if err != nil {
			t.Fatalf("CatchUpUsageMonitoringStats: %v", err)
		}
		if !res.Pending {
			break
		}
	}
	for {
		res, err := db.CatchUpUsageMonitoringProjection(ctx, 100, baseMS+20_000)
		if err != nil {
			t.Fatalf("CatchUpUsageMonitoringProjection: %v", err)
		}
		if !res.Pending {
			break
		}
	}

	svc := New(db, true)
	fromMS := baseMS
	toMS := baseMS + 2*60*60*1000
	includeFailedTrue := true
	includeFailedFalse := false

	fullInclude := Include{
		Summary:        true,
		Timeline:       true,
		ModelStats:     true,
		ModelShare:     true,
		ProviderStats:  true,
		ChannelShare:   true,
		AccountStats:   true,
		APIKeyStats:    true,
		FailureSources: true,
		TaskBuckets:    true,
		RecentFailures: 20,
		EventsPage:     &EventsPage{Limit: 20},
		FilterOptions:  true,
	}

	// 1. Unfiltered baseline: 7 total, 2 success, 5 failed, capability advertised.
	baseline, err := svc.Analytics(ctx, Request{
		FromMS:  fromMS,
		ToMS:    toMS,
		Filters: Filters{IncludeFailed: &includeFailedTrue},
		Include: fullInclude,
	})
	if err != nil {
		t.Fatalf("Analytics(baseline): %v", err)
	}
	if baseline.FilterCapabilities == nil || !baseline.FilterCapabilities.FailureStatusCodes {
		t.Fatalf("FilterCapabilities = %#v, want FailureStatusCodes=true", baseline.FilterCapabilities)
	}
	if baseline.Summary == nil || baseline.Summary.TotalCalls != 7 || baseline.Summary.SuccessCalls != 2 || baseline.Summary.FailureCalls != 5 {
		t.Fatalf("baseline summary = %#v, want 7/2/5", baseline.Summary)
	}

	// 1b. Empty FailureStatusCodes behaves identically to unfiltered.
	emptyFilterResp, err := svc.Analytics(ctx, Request{
		FromMS: fromMS,
		ToMS:   toMS,
		Filters: Filters{
			IncludeFailed:         &includeFailedTrue,
			FailureStatusCodes:    []int{},
			FailureStatusCodeMode: "exclude",
		},
		Include: Include{Summary: true, EventsPage: &EventsPage{Limit: 20}},
	})
	if err != nil {
		t.Fatalf("Analytics(empty codes): %v", err)
	}
	if emptyFilterResp.Summary.TotalCalls != 7 || emptyFilterResp.Events.TotalCount != 7 {
		t.Fatalf("empty filter summary/events = %d/%d, want 7/7", emptyFilterResp.Summary.TotalCalls, emptyFilterResp.Events.TotalCount)
	}

	// 2. all + exclude [429] -> 5 total, 2 success, 3 failed (400, 500, NULL kept; both 429 dropped)
	exclude429, err := svc.Analytics(ctx, Request{
		FromMS: fromMS,
		ToMS:   toMS,
		Filters: Filters{
			IncludeFailed:         &includeFailedTrue,
			FailureStatusCodes:    []int{429},
			FailureStatusCodeMode: "exclude",
		},
		Include: fullInclude,
	})
	if err != nil {
		t.Fatalf("Analytics(exclude 429): %v", err)
	}
	if exclude429.Summary == nil || exclude429.Summary.TotalCalls != 5 || exclude429.Summary.SuccessCalls != 2 || exclude429.Summary.FailureCalls != 3 {
		t.Fatalf("exclude 429 summary = %#v, want 5/2/3", exclude429.Summary)
	}
	if math.Abs(exclude429.Summary.SuccessRate-0.4) > 1e-6 {
		t.Fatalf("exclude 429 success_rate = %v, want 0.4", exclude429.Summary.SuccessRate)
	}
	if exclude429.Events == nil || exclude429.Events.TotalCount != 5 || len(exclude429.Events.Items) != 5 {
		t.Fatalf("exclude 429 events = %#v, want 5 items", exclude429.Events)
	}
	if len(exclude429.RecentFailures) != 3 {
		t.Fatalf("exclude 429 recent_failures len = %d, want 3", len(exclude429.RecentFailures))
	}
	// Verify account_stats, api_key_stats, model_stats, provider_stats, timeline sums all match summary (5/2/3)
	var accTotal, accSuccess, accFail int64
	for _, row := range exclude429.AccountStats {
		accTotal += row.Calls
		accSuccess += row.SuccessCalls
		accFail += row.FailureCalls
	}
	if accTotal != 5 || accSuccess != 2 || accFail != 3 {
		t.Fatalf("exclude 429 account_stats sum = %d/%d/%d, want 5/2/3", accTotal, accSuccess, accFail)
	}
	var keyTotal, keySuccess, keyFail int64
	for _, row := range exclude429.APIKeyStats {
		keyTotal += row.Calls
		keySuccess += row.SuccessCalls
		keyFail += row.FailureCalls
	}
	if keyTotal != 5 || keySuccess != 2 || keyFail != 3 {
		t.Fatalf("exclude 429 api_key_stats sum = %d/%d/%d, want 5/2/3", keyTotal, keySuccess, keyFail)
	}
	var modelTotal, modelSuccess, modelFail int64
	for _, row := range exclude429.ModelStats {
		modelTotal += row.Calls
		modelSuccess += row.SuccessCalls
		modelFail += row.FailureCalls
	}
	if modelTotal != 5 || modelSuccess != 2 || modelFail != 3 {
		t.Fatalf("exclude 429 model_stats sum = %d/%d/%d, want 5/2/3", modelTotal, modelSuccess, modelFail)
	}
	var provTotal, provSuccess, provFail int64
	for _, row := range exclude429.ProviderStats {
		provTotal += row.Calls
		provSuccess += row.SuccessCalls
		provFail += row.FailureCalls
	}
	if provTotal != 5 || provSuccess != 2 || provFail != 3 {
		t.Fatalf("exclude 429 provider_stats sum = %d/%d/%d, want 5/2/3", provTotal, provSuccess, provFail)
	}
	var tlTotal, tlSuccess, tlFail int64
	for _, pt := range exclude429.Timeline {
		tlTotal += pt.Calls
		tlSuccess += pt.Success
		tlFail += pt.Failure
	}
	if tlTotal != 5 || tlSuccess != 2 || tlFail != 3 {
		t.Fatalf("exclude 429 timeline sum = %d/%d/%d, want 5/2/3", tlTotal, tlSuccess, tlFail)
	}
	// Verify token total matches kept 5 events: 1200 + 1200 + 500 + 600 + 300 = 3800
	if exclude429.Summary.TotalTokens != 3800 {
		t.Fatalf("exclude 429 total_tokens = %d, want 3800", exclude429.Summary.TotalTokens)
	}
	// Verify average latency matches kept 5 events: (100+120+200+400+500)/5 = 264
	if exclude429.Summary.AverageLatencyMS == nil || math.Abs(*exclude429.Summary.AverageLatencyMS-264) > 1e-6 {
		t.Fatalf("exclude 429 average_latency_ms = %v, want 264", exclude429.Summary.AverageLatencyMS)
	}
	// Verify cost matches kept 5 events: input = 3400 tokens * 2.5/1e6 = 0.0085, output = 400 tokens * 10/1e6 = 0.004 => 0.0125
	if math.Abs(exclude429.Summary.TotalCost-0.0125) > 1e-9 {
		t.Fatalf("exclude 429 total_cost = %.9f, want 0.0125", exclude429.Summary.TotalCost)
	}
	// Verify filter_options stays populated from unfiltered base scope (all 7 calls across both auth indices).
	if exclude429.FilterOptions == nil || len(exclude429.FilterOptions.AccountStats) == 0 || exclude429.FilterOptions.AccountStats[0].Calls != 7 {
		t.Fatalf("exclude 429 filter_options.account_stats = %#v, want unfiltered 7 calls", exclude429.FilterOptions)
	}

	// 3. failed + exclude [429] -> 3 total, 0 success, 3 failed
	failedExclude429, err := svc.Analytics(ctx, Request{
		FromMS: fromMS,
		ToMS:   toMS,
		Filters: Filters{
			IncludeFailed:         &includeFailedTrue,
			FailedOnly:            true,
			FailureStatusCodes:    []int{429},
			FailureStatusCodeMode: "exclude",
		},
		Include: Include{Summary: true, EventsPage: &EventsPage{Limit: 20}},
	})
	if err != nil {
		t.Fatalf("Analytics(failed + exclude 429): %v", err)
	}
	if failedExclude429.Summary.TotalCalls != 3 || failedExclude429.Summary.SuccessCalls != 0 || failedExclude429.Summary.FailureCalls != 3 {
		t.Fatalf("failed+exclude 429 summary = %#v, want 3/0/3", failedExclude429.Summary)
	}

	// 4. success + exclude [429] -> 2 total, 2 success, 0 failed
	successExclude429, err := svc.Analytics(ctx, Request{
		FromMS: fromMS,
		ToMS:   toMS,
		Filters: Filters{
			IncludeFailed:         &includeFailedFalse,
			FailureStatusCodes:    []int{429},
			FailureStatusCodeMode: "exclude",
		},
		Include: Include{Summary: true, EventsPage: &EventsPage{Limit: 20}},
	})
	if err != nil {
		t.Fatalf("Analytics(success + exclude 429): %v", err)
	}
	if successExclude429.Summary.TotalCalls != 2 || successExclude429.Summary.SuccessCalls != 2 || successExclude429.Summary.FailureCalls != 0 {
		t.Fatalf("success+exclude 429 summary = %#v, want 2/2/0", successExclude429.Summary)
	}

	// 5. all + include [429] -> 2 total, 0 success, 2 failed (only HTTP 429 failures, NULL excluded)
	include429, err := svc.Analytics(ctx, Request{
		FromMS: fromMS,
		ToMS:   toMS,
		Filters: Filters{
			IncludeFailed:         &includeFailedTrue,
			FailureStatusCodes:    []int{429, 429},
			FailureStatusCodeMode: "include",
		},
		Include: Include{Summary: true, EventsPage: &EventsPage{Limit: 20}, RecentFailures: 20},
	})
	if err != nil {
		t.Fatalf("Analytics(include 429): %v", err)
	}
	if include429.Summary.TotalCalls != 2 || include429.Summary.SuccessCalls != 0 || include429.Summary.FailureCalls != 2 {
		t.Fatalf("include 429 summary = %#v, want 2/0/2", include429.Summary)
	}
	if len(include429.Events.Items) != 2 || len(include429.RecentFailures) != 2 {
		t.Fatalf("include 429 items/recent = %d/%d, want 2/2", len(include429.Events.Items), len(include429.RecentFailures))
	}

	// 5b. success + include [429] -> 0 total (cannot be both success and HTTP 429 failure)
	successInclude429, err := svc.Analytics(ctx, Request{
		FromMS: fromMS,
		ToMS:   toMS,
		Filters: Filters{
			IncludeFailed:         &includeFailedFalse,
			FailureStatusCodes:    []int{429},
			FailureStatusCodeMode: "include",
		},
		Include: Include{Summary: true, EventsPage: &EventsPage{Limit: 20}},
	})
	if err != nil {
		t.Fatalf("Analytics(success + include 429): %v", err)
	}
	if successInclude429.Summary.TotalCalls != 0 || len(successInclude429.Events.Items) != 0 {
		t.Fatalf("success+include 429 = %d/%d, want 0/0", successInclude429.Summary.TotalCalls, len(successInclude429.Events.Items))
	}

	// 6. exclude [429, 500] (dedup + omitted mode defaults to exclude) -> 4 total, 2 success, 2 failed (400 + NULL kept)
	exclude429And500, err := svc.Analytics(ctx, Request{
		FromMS: fromMS,
		ToMS:   toMS,
		Filters: Filters{
			IncludeFailed:      &includeFailedTrue,
			FailureStatusCodes: []int{500, 429, 429},
		},
		Include: Include{Summary: true, EventsPage: &EventsPage{Limit: 20}},
	})
	if err != nil {
		t.Fatalf("Analytics(exclude 429,500): %v", err)
	}
	if exclude429And500.Summary.TotalCalls != 4 || exclude429And500.Summary.SuccessCalls != 2 || exclude429And500.Summary.FailureCalls != 2 {
		t.Fatalf("exclude 429,500 summary = %#v, want 4/2/2", exclude429And500.Summary)
	}

	// 7. Special case: failed=true with HTTP 200 business failure + combined filter with fail_code & api_key_hash
	evFail200 := monitoringEvent("fail-http-200", baseMS+8000, "free-model", "a1", "s1", true, 100, 0, 0, 0, 100, nil)
	evFail200.APIKeyHash = keyAlpha
	evFail200.FailStatusCode = 200
	evFail200.FailCode = "biz_error"
	if _, err := db.UsageEvents.InsertBatch(ctx, []usage.Event{evFail200}); err != nil {
		t.Fatalf("InsertBatch(fail-http-200): %v", err)
	}
	// include [200] returns ONLY the failed HTTP 200 event, NOT the two success 200 events!
	include200, err := svc.Analytics(ctx, Request{
		FromMS: fromMS,
		ToMS:   toMS,
		Filters: Filters{
			IncludeFailed:         &includeFailedTrue,
			FailureStatusCodes:    []int{200},
			FailureStatusCodeMode: "include",
		},
		Include: Include{Summary: true, EventsPage: &EventsPage{Limit: 20}},
	})
	if err != nil {
		t.Fatalf("Analytics(include 200): %v", err)
	}
	if include200.Summary.TotalCalls != 1 || include200.Summary.FailureCalls != 1 || include200.Summary.SuccessCalls != 0 {
		t.Fatalf("include 200 summary = %#v, want 1/0/1", include200.Summary)
	}
	// Explicit $0 configured price preserves #1668 configured_zero (not pricing_unavailable!).
	if include200.Summary.PricingUnavailable || include200.Summary.PricingPartial {
		t.Fatalf("include 200 pricing flags = unavailable:%v partial:%v, want false/false for explicit $0",
			include200.Summary.PricingUnavailable, include200.Summary.PricingPartial)
	}

	// exclude [200] drops ONLY the failed HTTP 200 event while preserving both success 200 events!
	exclude200, err := svc.Analytics(ctx, Request{
		FromMS: fromMS,
		ToMS:   toMS,
		Filters: Filters{
			IncludeFailed:         &includeFailedTrue,
			FailureStatusCodes:    []int{200},
			FailureStatusCodeMode: "exclude",
		},
		Include: Include{Summary: true, EventsPage: &EventsPage{Limit: 20}},
	})
	if err != nil {
		t.Fatalf("Analytics(exclude 200): %v", err)
	}
	if exclude200.Summary.TotalCalls != 7 || exclude200.Summary.SuccessCalls != 2 || exclude200.Summary.FailureCalls != 5 {
		t.Fatalf("exclude 200 summary = %#v, want 7/2/5", exclude200.Summary)
	}

	// 8. Combined filter with APIKeyHashes + FailCode + FailureStatusCodes
	combined, err := svc.Analytics(ctx, Request{
		FromMS: fromMS,
		ToMS:   toMS,
		Filters: Filters{
			IncludeFailed:         &includeFailedTrue,
			APIKeyHashes:          []string{keyBeta},
			FailureStatusCodes:    []int{429},
			FailureStatusCodeMode: "exclude",
		},
		Include: Include{Summary: true, EventsPage: &EventsPage{Limit: 20}},
	})
	if err != nil {
		t.Fatalf("Analytics(combined): %v", err)
	}
	// key-beta has fail-429-b (dropped), fail-500 (kept), fail-null (kept) -> 2 calls
	if combined.Summary.TotalCalls != 2 || combined.Summary.FailureCalls != 2 {
		t.Fatalf("combined key-beta exclude 429 = %#v, want 2/0/2", combined.Summary)
	}

	// 9. Validation fail-closed checks: invalid code, unknown mode, >64 codes
	if _, err := svc.Analytics(ctx, Request{
		FromMS:  fromMS,
		ToMS:    toMS,
		Filters: Filters{FailureStatusCodes: []int{99}, FailureStatusCodeMode: "exclude"},
		Include: Include{Summary: true},
	}); err == nil {
		t.Fatal("expected error for status code 99, got nil")
	}
	if _, err := svc.Analytics(ctx, Request{
		FromMS:  fromMS,
		ToMS:    toMS,
		Filters: Filters{FailureStatusCodes: []int{600}, FailureStatusCodeMode: "exclude"},
		Include: Include{Summary: true},
	}); err == nil {
		t.Fatal("expected error for status code 600, got nil")
	}
	if _, err := svc.Analytics(ctx, Request{
		FromMS:  fromMS,
		ToMS:    toMS,
		Filters: Filters{FailureStatusCodes: []int{429}, FailureStatusCodeMode: "bogus"},
		Include: Include{Summary: true},
	}); err == nil {
		t.Fatal("expected error for unknown mode, got nil")
	}
	tooMany := make([]int, 65)
	for i := range tooMany {
		tooMany[i] = 400 + i
	}
	if _, err := svc.Analytics(ctx, Request{
		FromMS:  fromMS,
		ToMS:    toMS,
		Filters: Filters{FailureStatusCodes: tooMany, FailureStatusCodeMode: "exclude"},
		Include: Include{Summary: true},
	}); err == nil {
		t.Fatal("expected error for 65 status codes, got nil")
	}
}

func TestAnalyticsFailureStatusCodeFilterArchivedRawDeletedCoverageDisclosed(t *testing.T) {
	ctx := context.Background()
	db := newMonitoringTestStore(t)
	baseMS := time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC).UnixMilli()

	// Insert one archived event (to be raw-deleted), one live 429 failure, and one live success.
	evArchived := monitoringEvent("arch-deleted-1", baseMS+500, "gpt-4o", "a1", "s1", true, 100, 0, 0, 0, 100, nil)
	evArchived.FailStatusCode = 500
	evLiveOK := monitoringEvent("arch-live-ok", baseMS+1000, "gpt-4o", "a1", "s1", false, 100, 50, 0, 0, 150, nil)
	evLive429 := monitoringEvent("arch-live-429", baseMS+2000, "gpt-4o", "a1", "s1", true, 100, 0, 0, 0, 100, nil)
	evLive429.FailStatusCode = 429
	if _, err := db.UsageEvents.InsertBatch(ctx, []usage.Event{evArchived, evLiveOK, evLive429}); err != nil {
		t.Fatalf("InsertBatch: %v", err)
	}

	// Simulate archiving and raw-deleting evArchived within the same time window so
	// UsageArchives.RawCoverage reports RawDeletedEventCount == 1.
	for _, stmt := range []string{
		fmt.Sprintf(`insert into usage_archive_runs (
			id, mode, schema_version, format, status, cutoff_timestamp_ms, target_event_id, event_count, created_at_ms, updated_at_ms
		) values ('run-arch-1', 'manual', 1, 'gzip-jsonl-v1', 'completed', %d, 1, 1, %d, %d)`, baseMS+5000, baseMS+5000, baseMS+5000),
		fmt.Sprintf(`insert into usage_archive_segments (
			run_id, sequence, status, file_name, first_event_id, last_event_id,
			min_timestamp_ms, max_timestamp_ms, event_count, uncompressed_bytes,
			compressed_bytes, content_sha256, event_hash_digest, created_at_ms
		) values ('run-arch-1', 1, 'verified', 'seg-1.jsonl.gz', 1, 1, %d, %d, 1, 100, 50, 'sha', 'digest', %d)`, baseMS+500, baseMS+500, baseMS+5000),
		fmt.Sprintf(`insert into usage_archive_event_refs (
			event_hash, run_id, segment_sequence, raw_event_id, timestamp_ms, archived_at_ms, raw_deleted_at_ms
		) select event_hash, 'run-arch-1', 1, id, timestamp_ms, %d, %d from usage_events where event_hash = '%s'`, baseMS+5000, baseMS+6000, evArchived.EventHash),
		fmt.Sprintf(`update usage_event_identity_ledger set raw_event_id = null where event_hash = '%s'`, evArchived.EventHash),
		fmt.Sprintf(`delete from usage_events where event_hash = '%s'`, evArchived.EventHash),
		`insert into usage_archive_deleted_coverage_daily
		select timestamp_ms / 86400000, count(*), min(timestamp_ms), max(timestamp_ms)
		from usage_archive_event_refs group by timestamp_ms / 86400000`,
	} {
		if _, err := db.SQLDB().ExecContext(ctx, stmt); err != nil {
			t.Fatalf("archive fixture stmt %q: %v", stmt, err)
		}
	}

	svc := New(db, true)
	includeFailed := true
	resp, err := svc.Analytics(ctx, Request{
		FromMS: baseMS,
		ToMS:   baseMS + 2*60*60*1000,
		Filters: Filters{
			IncludeFailed:         &includeFailed,
			FailureStatusCodes:    []int{429},
			FailureStatusCodeMode: "exclude",
		},
		Include: Include{
			Summary:    true,
			EventsPage: &EventsPage{Limit: 10},
		},
	})
	if err != nil {
		t.Fatalf("Analytics(archived + exclude 429): %v", err)
	}
	if resp.Summary == nil || resp.Summary.TotalCalls != 1 || resp.Summary.SuccessCalls != 1 {
		t.Fatalf("summary = %#v, want 1 live success", resp.Summary)
	}
	if resp.Events == nil || len(resp.Events.Items) != 1 || resp.Events.TotalCount != 1 {
		t.Fatalf("archived+all+exclude429 with summary: events = %#v, want len=1 total_count=1", resp.Events)
	}
	if resp.Coverage == nil {
		t.Fatal("expected Coverage warning when archived raw-deleted events exist in filtered range")
	}
	if resp.Coverage.RawDeletedEventCount != 1 || resp.Coverage.RawComplete {
		t.Fatalf("coverage = %#v, want RawDeletedEventCount=1 RawComplete=false", resp.Coverage)
	}
	if !slices.Contains(resp.Coverage.FidelityLimitations, "failure_status_code_filter_requires_raw_events") {
		t.Fatalf("FidelityLimitations = %v, want failure_status_code_filter_requires_raw_events", resp.Coverage.FidelityLimitations)
	}

	// Same archived + all + exclude 429 WITHOUT summary must ALSO report filtered total_count=1 (not unfiltered raw_event_count=2).
	respEventsOnly, err := svc.Analytics(ctx, Request{
		FromMS: baseMS,
		ToMS:   baseMS + 2*60*60*1000,
		Filters: Filters{
			IncludeFailed:         &includeFailed,
			FailureStatusCodes:    []int{429},
			FailureStatusCodeMode: "exclude",
		},
		Include: Include{
			EventsPage: &EventsPage{Limit: 10},
		},
	})
	if err != nil {
		t.Fatalf("Analytics(archived + exclude 429 events only): %v", err)
	}
	if respEventsOnly.Events == nil || len(respEventsOnly.Events.Items) != 1 || respEventsOnly.Events.TotalCount != 1 {
		t.Fatalf("archived+all+exclude429 without summary: events = %#v, want len=1 total_count=1", respEventsOnly.Events)
	}

	// Cube with archived raw-deleted history + status filter must also disclose failure_status_code_filter_requires_raw_events.
	cubeResp, err := svc.AnalyticsCube(ctx, AnalyticsCubeRequest{
		FromMS: baseMS,
		ToMS:   baseMS + 2*60*60*1000,
		Filters: Filters{
			IncludeFailed:         &includeFailed,
			FailureStatusCodes:    []int{429},
			FailureStatusCodeMode: "exclude",
		},
	})
	if err != nil {
		t.Fatalf("AnalyticsCube(archived + exclude 429): %v", err)
	}
	if !slices.Contains(cubeResp.Coverage.FidelityLimitations, "failure_status_code_filter_requires_raw_events") {
		t.Fatalf("cube FidelityLimitations = %v, want failure_status_code_filter_requires_raw_events", cubeResp.Coverage.FidelityLimitations)
	}

	// Telemetry whose previous mover window contains raw-deleted history must not fabricate movers and must disclose limitation.
	telemetryResp, err := svc.AnalyticsTelemetry(ctx, AnalyticsTelemetryRequest{
		FromMS:    baseMS + 2*60*60*1000,
		ToMS:      baseMS + 4*60*60*1000,
		Dimension: "model",
		Filters: Filters{
			IncludeFailed:         &includeFailed,
			FailureStatusCodes:    []int{429},
			FailureStatusCodeMode: "exclude",
		},
	})
	if err != nil {
		t.Fatalf("AnalyticsTelemetry(prev archived + exclude 429): %v", err)
	}
	if telemetryResp.Movers.BaselineMode != BaselineModeUnavailable || len(telemetryResp.Movers.Risers) != 0 || len(telemetryResp.Movers.Fallers) != 0 {
		t.Fatalf("expected movers suppressed when previous window raw-deleted, got %#v", telemetryResp.Movers)
	}
	if telemetryResp.Coverage.AnalyticsCoverage == nil || !slices.Contains(telemetryResp.Coverage.AnalyticsCoverage.FidelityLimitations, "failure_status_code_filter_requires_raw_events") {
		t.Fatalf("telemetry coverage.analytics_coverage = %#v, want failure_status_code_filter_requires_raw_events", telemetryResp.Coverage.AnalyticsCoverage)
	}
}

func TestAnalyticsFailureStatusCodeFilterQueryPlanAndPerformance(t *testing.T) {
	ctx := context.Background()
	db := newMonitoringTestStore(t)
	baseMS := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC).UnixMilli()

	// Seed 3,000 realistic synthetic events (60% success, 25% 429, 10% 500, 5% NULL fail)
	const totalEvents = 3000
	batch := make([]usage.Event, 0, totalEvents)
	for i := range totalEvents {
		ts := baseMS + int64(i)*1000
		mod := i % 20
		failed := mod >= 12
		statusCode := 0
		if mod >= 12 && mod < 17 {
			statusCode = 429
		} else if mod >= 17 && mod < 19 {
			statusCode = 500
		}
		ev := monitoringEvent(
			fmt.Sprintf("perf-ev-%05d", i),
			ts,
			"gpt-4o",
			fmt.Sprintf("acc-%d", i%5),
			fmt.Sprintf("src-%d", i%5),
			failed,
			100, 20, 0, 0, 120,
			nil,
		)
		ev.FailStatusCode = statusCode
		batch = append(batch, ev)
	}
	if _, err := db.UsageEvents.InsertBatch(ctx, batch); err != nil {
		t.Fatalf("InsertBatch: %v", err)
	}

	// Verify EXPLAIN QUERY PLAN uses bounded index for both range-scoped exclude and failed-only include.
	explain := func(query string, args ...any) string {
		t.Helper()
		rows, err := db.SQLDB().QueryContext(ctx, "explain query plan "+query, args...)
		if err != nil {
			t.Fatalf("explain query plan: %v", err)
		}
		defer rows.Close()
		var lines []string
		for rows.Next() {
			var id, parent, notUsed int
			var detail string
			if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
				t.Fatalf("scan plan: %v", err)
			}
			lines = append(lines, detail)
		}
		return strings.Join(lines, " | ")
	}
	// Activate the production post-startup query indexes already defined by schema maintenance.
	for _, indexName := range []string{"idx_usage_events_timestamp", "idx_usage_events_failed_ts"} {
		if err := sqliterepo.PrepareSingleDerivedIndex(ctx, db.SQLDB(), indexName); err != nil {
			t.Fatalf("PrepareSingleDerivedIndex(%s): %v", indexName, err)
		}
	}
	// Log existing indexes and verify SQLite uses bounded indexes (no unbounded scan).
	idxRows, err := db.SQLDB().QueryContext(ctx, `select name from sqlite_master where type = 'index' and tbl_name = 'usage_events'`)
	if err != nil {
		t.Fatalf("list indexes: %v", err)
	}
	var idxNames []string
	for idxRows.Next() {
		var name string
		if err := idxRows.Scan(&name); err == nil {
			idxNames = append(idxNames, name)
		}
	}
	_ = idxRows.Close()
	t.Logf("usage_events indexes: %v", idxNames)

	excludePlan := explain(`
		select count(*) from usage_events
		where timestamp_ms >= ? and timestamp_ms < ?
		and (failed = 0 or fail_status_code is null or fail_status_code not in (select value from json_each(?)))
	`, baseMS, baseMS+600_000, "[429,500]")
	includePlan := explain(`
		select count(*) from usage_events
		where timestamp_ms >= ? and timestamp_ms < ?
		and (failed = 1 and fail_status_code is not null and fail_status_code in (select value from json_each(?)))
	`, baseMS, baseMS+600_000, "[429]")
	planText := "exclude=" + excludePlan + " ; include=" + includePlan
	t.Logf("query plans: %s", planText)
	if !strings.Contains(strings.ToLower(excludePlan), "idx_usage_events_") {
		t.Fatalf("expected index usage in exclude query plan, got: %s", excludePlan)
	}
	if !strings.Contains(strings.ToLower(includePlan), "idx_usage_events_failed_ts") {
		t.Fatalf("expected idx_usage_events_failed_ts in include query plan, got: %s", includePlan)
	}

	svc := New(db, true)
	includeFailed := true
	start := time.Now()
	resp, err := svc.Analytics(ctx, Request{
		FromMS: baseMS,
		ToMS:   baseMS + int64(totalEvents)*1000 + 1000,
		Filters: Filters{
			IncludeFailed:         &includeFailed,
			FailureStatusCodes:    []int{429, 500},
			FailureStatusCodeMode: "exclude",
		},
		Include: Include{
			Summary:        true,
			SummaryProfile: "compact",
			AccountStats:   true,
			APIKeyStats:    true,
			EventsPage:     &EventsPage{Limit: 100},
		},
	})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Analytics(perf): %v", err)
	}
	// 60% success (1800) + 5% NULL fail (150) = 1950 kept
	if resp.Summary.TotalCalls != 1950 || resp.Summary.SuccessCalls != 1800 || resp.Summary.FailureCalls != 150 {
		t.Fatalf("perf summary = %#v, want 1950/1800/150", resp.Summary)
	}
	t.Logf("3000-event exclude [429,500] compact+accounts+apikeys+events took %s; plan=%s", elapsed, planText)
}
