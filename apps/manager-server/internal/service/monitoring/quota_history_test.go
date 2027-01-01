package monitoring

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"testing"
	"time"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	quotasnapshotrepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/quotasnapshot"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/usagemonitoring"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/pricing"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/store"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usageidentity"
)

func TestComputeQuotaCycleYieldAC04FixtureAndResetBreak(t *testing.T) {
	// AC-04 synthetic fixture:
	// Remaining 100 -> 99 (0.4M tokens, single_point) -> 96 (1.2M tokens, interval_mean),
	// followed by a reset back to 100 (break segment, not connected).
	baseMS := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC).UnixMilli()
	durSec := int64(5 * 3600)

	snaps := []QuotaYieldSnapshotInput{
		{ID: 1, ObservedAtMS: baseMS + 1000, Source: "response_header", RemainingPercent: new(100.0)},
		{ID: 2, ObservedAtMS: baseMS + 60_000, Source: "response_header", RemainingPercent: new(99.0)},
		{ID: 3, ObservedAtMS: baseMS + 120_000, Source: "response_header", RemainingPercent: new(96.0)},
		{ID: 4, ObservedAtMS: baseMS + 180_000, Source: "response_header", RemainingPercent: new(100.0)},
	}
	events := []QuotaYieldEventInput{
		// Segment 1: (base+1000, base+60000] -> 0.4M tokens, $2.00
		{EventID: 10, TimestampMS: baseMS + 30_000, TotalTokens: 200_000, Priced: true, CostUSD: 1.0},
		{EventID: 11, TimestampMS: baseMS + 60_000, TotalTokens: 200_000, Priced: true, CostUSD: 1.0},
		// Segment 2: (base+60000, base+120000] -> 1.2M tokens, $6.00
		{EventID: 12, TimestampMS: baseMS + 90_000, TotalTokens: 600_000, Priced: true, CostUSD: 3.0},
		{EventID: 13, TimestampMS: baseMS + 120_000, TotalTokens: 600_000, Priced: true, CostUSD: 3.0},
		// After drop, during reset transition (base+120000, base+180000] -> belongs to break segment, not yield
		{EventID: 14, TimestampMS: baseMS + 150_000, TotalTokens: 100_000, Priced: true, CostUSD: 0.5},
	}

	res := ComputeQuotaCycleYield(baseMS, baseMS+5*3600*1000, "closed", "exact", &durSec, snaps, events)

	if len(res.Segments) != 3 {
		t.Fatalf("segments len = %d, want 3 (%+v)", len(res.Segments), res.Segments)
	}
	if res.Segments[0].Kind != "single_point" || res.Segments[0].TotalTokens != 400_000 || res.Segments[0].Requests != 2 {
		t.Fatalf("seg[0] = %+v, want single_point 400k / 2 req", res.Segments[0])
	}
	if res.Segments[1].Kind != "interval_mean" || res.Segments[1].TotalTokens != 1_200_000 || res.Segments[1].Requests != 2 {
		t.Fatalf("seg[1] = %+v, want interval_mean 1.2M / 2 req", res.Segments[1])
	}
	if res.Segments[2].Kind != "break" || res.Segments[2].BreakReason != "reset" {
		t.Fatalf("seg[2] = %+v, want break(reset)", res.Segments[2])
	}
	if len(res.CurvePoints) != 4 || res.CurvePoints[3].BreakBefore != "reset" {
		t.Fatalf("curve break = %+v, want BreakBefore=reset on point 3", res.CurvePoints)
	}

	if !res.Yield.Eligible {
		t.Fatalf("yield.Eligible = false, want true (%+v)", res.Yield)
	}
	if math.Abs(res.Yield.ValidDropPP-4.0) > 1e-6 {
		t.Fatalf("valid_drop_pp = %v, want 4.0", res.Yield.ValidDropPP)
	}
	if res.Yield.TokensPerPP == nil || math.Abs(*res.Yield.TokensPerPP-400_000) > 1e-3 {
		t.Fatalf("tokens_per_pp = %v, want 400000", res.Yield.TokensPerPP)
	}
	if res.Yield.RequestsPerPP == nil || math.Abs(*res.Yield.RequestsPerPP-1.0) > 1e-6 {
		t.Fatalf("requests_per_pp = %v, want 1.0", res.Yield.RequestsPerPP)
	}
	if res.Yield.CostPerPP == nil || math.Abs(*res.Yield.CostPerPP-2.0) > 1e-6 {
		t.Fatalf("cost_per_pp = %v, want 2.0", res.Yield.CostPerPP)
	}

	// Verify exact partition conservation: pre_baseline + all segments + pending_tail == cycle_observed.
	var sumTok, sumReq int64
	sumTok += res.PreBaseline.TotalTokens + res.PendingTail.TotalTokens
	sumReq += res.PreBaseline.Requests + res.PendingTail.Requests
	for _, seg := range res.Segments {
		sumTok += seg.TotalTokens
		sumReq += seg.Requests
	}
	if sumTok != res.CycleObserved.TotalTokens || sumReq != res.CycleObserved.Requests {
		t.Fatalf("partition mismatch: sum=(%d tok, %d req) vs cycle=(%d tok, %d req)",
			sumTok, sumReq, res.CycleObserved.TotalTokens, res.CycleObserved.Requests)
	}
}

func TestComputeQuotaCycleYieldFlatHoldPendingTailPreBaselineAndPartialCost(t *testing.T) {
	baseMS := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC).UnixMilli()
	durSec := int64(5 * 3600)

	// Sub-point drop 100.0 -> 99.6 (after flat hold) and trailing flat hold at 99.6.
	snaps := []QuotaYieldSnapshotInput{
		{ID: 1, ObservedAtMS: baseMS + 10_000, Source: "api_query", RemainingPercent: new(100.0)},
		{ID: 2, ObservedAtMS: baseMS + 20_000, Source: "api_query", RemainingPercent: new(100.0)},
		{ID: 3, ObservedAtMS: baseMS + 30_000, Source: "api_query", RemainingPercent: new(99.6)},
		{ID: 4, ObservedAtMS: baseMS + 40_000, Source: "api_query", RemainingPercent: new(99.6)},
	}
	events := []QuotaYieldEventInput{
		// Before first snapshot -> pre_baseline, never back-projected
		{EventID: 1, TimestampMS: baseMS + 5_000, TotalTokens: 50_000, Priced: true, CostUSD: 0.25},
		// During flat hold (10s..20s] -> accumulates into drop at 30s
		{EventID: 2, TimestampMS: baseMS + 15_000, TotalTokens: 100_000, Priced: true, CostUSD: 0.50},
		// At exact api_query boundary 30s -> triggers boundary_uncertain, unpriced -> partial cost coverage
		{EventID: 3, TimestampMS: baseMS + 30_000, TotalTokens: 100_000, Priced: false, CostUSD: 0},
		// Trailing un-dropped period after 30s -> pending_tail
		{EventID: 4, TimestampMS: baseMS + 35_000, TotalTokens: 80_000, Priced: true, CostUSD: 0.40},
		// Outside cycle end -> clipped out
		{EventID: 5, TimestampMS: baseMS + 5*3600*1000, TotalTokens: 999_000, Priced: true, CostUSD: 5.0},
	}

	res := ComputeQuotaCycleYield(baseMS, baseMS+5*3600*1000, "active", "derived", &durSec, snaps, events)

	if res.PreBaseline.Requests != 1 || res.PreBaseline.TotalTokens != 50_000 {
		t.Fatalf("pre_baseline = %+v, want 1 req / 50k tok", res.PreBaseline)
	}
	if res.PendingTail.Requests != 1 || res.PendingTail.TotalTokens != 80_000 {
		t.Fatalf("pending_tail = %+v, want 1 req / 80k tok", res.PendingTail)
	}
	if len(res.Segments) != 1 {
		t.Fatalf("segments len = %d, want 1", len(res.Segments))
	}
	seg := res.Segments[0]
	if seg.Kind != "sub_point" {
		t.Fatalf("seg.Kind = %q, want sub_point", seg.Kind)
	}
	if seg.DropPP == nil || math.Abs(*seg.DropPP-0.4) > 1e-6 {
		t.Fatalf("seg.DropPP = %v, want 0.4 (source precision preserved)", seg.DropPP)
	}
	if seg.SnapshotSamples != 3 {
		t.Fatalf("seg.SnapshotSamples = %d, want 3 (includes flat hold)", seg.SnapshotSamples)
	}
	if !seg.BoundaryUncertain || seg.BoundaryEventCount != 1 {
		t.Fatalf("boundary uncertainty = (%v, %d), want (true, 1)", seg.BoundaryUncertain, seg.BoundaryEventCount)
	}
	if seg.TotalTokens != 200_000 || seg.Requests != 2 {
		t.Fatalf("seg usage = (%d tok, %d req), want (200k, 2)", seg.TotalTokens, seg.Requests)
	}
	if seg.CostUSD != nil || seg.CostCoverage != "partial" {
		t.Fatalf("partial cost must not emit fake cost: cost=%v coverage=%q", seg.CostUSD, seg.CostCoverage)
	}
	if res.Yield.CostPerPP != nil || res.Yield.CostCoverage != "partial" {
		t.Fatalf("yield cost_per_pp must be nil under partial pricing: %+v", res.Yield)
	}
	// 200,000 / 0.4 = 500,000 tokens per pp
	if res.Yield.TokensPerPP == nil || math.Abs(*res.Yield.TokensPerPP-500_000) > 1e-3 {
		t.Fatalf("tokens_per_pp = %v, want 500000", res.Yield.TokensPerPP)
	}
}

func TestComputeQuotaCycleYieldBreaksOnGapSourceConflictAndProvisional(t *testing.T) {
	baseMS := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC).UnixMilli()
	durSec := int64(5 * 3600) // gap threshold = 2h

	snaps := []QuotaYieldSnapshotInput{
		{ID: 1, ObservedAtMS: baseMS + 1000, Source: "response_header", RemainingPercent: new(100.0)},
		// Gap > 2h -> gap_exceeded
		{ID: 2, ObservedAtMS: baseMS + 3*3600*1000, Source: "response_header", RemainingPercent: new(95.0)},
		// Source change -> source_discontinuity (distinct clean timestamp before conflict)
		{ID: 3, ObservedAtMS: baseMS + 3*3600*1000 + 30_000, Source: "api_query", RemainingPercent: new(94.0)},
		// Same timestamp different values -> grouped into a single conflict break without admitting a drop into T
		{ID: 4, ObservedAtMS: baseMS + 3*3600*1000 + 60_000, Source: "api_query", RemainingPercent: new(93.0)},
		{ID: 5, ObservedAtMS: baseMS + 3*3600*1000 + 60_000, Source: "api_query", RemainingPercent: new(91.0)},
		// Next clean snapshot re-establishes baseline after conflict break
		{ID: 6, ObservedAtMS: baseMS + 3*3600*1000 + 120_000, Source: "api_query", RemainingPercent: new(91.0)},
		// Subsequent clean drop is valid
		{ID: 7, ObservedAtMS: baseMS + 3*3600*1000 + 180_000, Source: "api_query", RemainingPercent: new(90.0)},
	}
	events := []QuotaYieldEventInput{
		// Event at exact closing response_header timestamp must mark boundary_uncertain without provenance
		{EventID: 1, TimestampMS: baseMS + 3*3600*1000 + 150_000, TotalTokens: 300_000, Priced: true, CostUSD: 1.5},
		{EventID: 2, TimestampMS: baseMS + 3*3600*1000 + 180_000, TotalTokens: 100_000, Priced: true, CostUSD: 0.5},
	}

	res := ComputeQuotaCycleYield(baseMS, baseMS+5*3600*1000, "closed", "exact", &durSec, snaps, events)
	if res.Yield.BreakSegmentCount != 4 || res.Yield.ValidSegmentCount != 1 {
		t.Fatalf("breaks=%d valid=%d, want 4 breaks and 1 valid (%+v)", res.Yield.BreakSegmentCount, res.Yield.ValidSegmentCount, res.Segments)
	}
	if res.Segments[0].BreakReason != "gap_exceeded" ||
		res.Segments[1].BreakReason != "source_discontinuity" ||
		res.Segments[2].BreakReason != "conflict" ||
		res.Segments[3].BreakReason != "conflict" ||
		res.Segments[4].Kind != "single_point" {
		t.Fatalf("unexpected segment sequence: %+v", res.Segments)
	}
	if !res.Segments[4].BoundaryUncertain || res.Segments[4].BoundaryEventCount != 1 {
		t.Fatalf("exact boundary tie must mark boundary_uncertain even for single event: %+v", res.Segments[4])
	}
	// Even for a single response_header event at the exact boundary, timestamp ties must remain boundary_uncertain.
	rhSnaps := []QuotaYieldSnapshotInput{
		{ID: 10, ObservedAtMS: baseMS + 1000, Source: "response_header", RemainingPercent: new(100.0)},
		{ID: 11, ObservedAtMS: baseMS + 2000, Source: "response_header", RemainingPercent: new(99.0)},
	}
	rhEvents := []QuotaYieldEventInput{
		{EventID: 10, TimestampMS: baseMS + 2000, TotalTokens: 1000, Priced: true, CostUSD: 0.01},
	}
	rhRes := ComputeQuotaCycleYield(baseMS, baseMS+60_000, "closed", "exact", &durSec, rhSnaps, rhEvents)
	if len(rhRes.Segments) != 1 || !rhRes.Segments[0].BoundaryUncertain || rhRes.Segments[0].BoundaryEventCount != 1 {
		t.Fatalf("response_header single-event tie must remain boundary_uncertain: %+v", rhRes.Segments)
	}

	// Provisional cycle must emit zero valid drop segments, mark curve points disconnected, and suppress ratios.
	prov := ComputeQuotaCycleYield(baseMS, baseMS+5*3600*1000, "provisional", "inferred", &durSec, snaps, events)
	if prov.Yield.Eligible || prov.Yield.IneligibleReason != "provisional_boundary" || prov.Yield.TokensPerPP != nil {
		t.Fatalf("provisional yield = %+v, want ineligible(provisional_boundary)", prov.Yield)
	}
	if prov.Yield.ValidSegmentCount != 0 || prov.Yield.BreakSegmentCount == 0 {
		t.Fatalf("provisional cycle must not emit valid drop segments: valid=%d breaks=%d", prov.Yield.ValidSegmentCount, prov.Yield.BreakSegmentCount)
	}
	for i := 1; i < len(prov.CurvePoints); i++ {
		if prov.CurvePoints[i].BreakBefore == "" {
			t.Fatalf("provisional curve point %d missing BreakBefore: %+v", i, prov.CurvePoints[i])
		}
	}
}

func TestServiceQuotaHistoryPaginationLateEventAndAccountIsolation(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "quota-history.sqlite"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	if err := st.SaveModelPrices(ctx, map[string]store.ModelPrice{
		"gpt-5": {
			Prompt:               2.0,
			Completion:           10.0,
			PromptConfigured:     true,
			CompletionConfigured: true,
		},
	}); err != nil {
		t.Fatalf("SaveModelPrices: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Minute)
	c1Start := now.Add(-12 * time.Hour).UnixMilli()
	c1End := now.Add(-7 * time.Hour).UnixMilli()
	c2Start := now.Add(-6 * time.Hour).UnixMilli()
	c2End := now.Add(-1 * time.Hour).UnixMilli()
	durSec := int64(5 * 3600)

	acctA := QuotaHistoryAccountTarget{
		AuthFileSnapshot:     "codex-alpha.json",
		AuthIndex:            "idx-alpha",
		AuthProviderSnapshot: "codex",
		AccountSnapshot:      "alpha@example.com",
	}
	keyA, ok := usageidentity.AccountKey(usageidentity.Fields{
		AuthFileSnapshot:     acctA.AuthFileSnapshot,
		AuthIndex:            acctA.AuthIndex,
		AuthProviderSnapshot: acctA.AuthProviderSnapshot,
		AccountSnapshot:      acctA.AccountSnapshot,
	})
	if !ok {
		t.Fatal("failed to compute keyA")
	}

	acctB := QuotaHistoryAccountTarget{
		AuthFileSnapshot:     "codex-beta.json",
		AuthIndex:            "idx-beta",
		AuthProviderSnapshot: "codex",
		AccountSnapshot:      "beta@example.com",
	}
	keyB, ok := usageidentity.AccountKey(usageidentity.Fields{
		AuthFileSnapshot:     acctB.AuthFileSnapshot,
		AuthIndex:            acctB.AuthIndex,
		AuthProviderSnapshot: acctB.AuthProviderSnapshot,
		AccountSnapshot:      acctB.AccountSnapshot,
	})
	if !ok {
		t.Fatal("failed to compute keyB")
	}

	writes := []model.AccountQuotaObservationWrite{
		{
			Observation: model.AccountQuotaObservation{
				ObservationHash:   "obs-a-c1-1",
				AccountKey:        keyA,
				Provider:          "codex",
				Source:            "response_header",
				InventoryScopeKey: "codex",
				InventoryMode:     "partial",
				ObservedAtMS:      c1Start + 1000,
				WindowCount:       1,
				CreatedAtMS:       c1Start + 1000,
			},
			Snapshots: []model.AccountQuotaSnapshot{{
				AccountKey: keyA, Provider: "codex", ProviderWindowID: "five-hour", WindowLabel: "5h Window",
				WindowKind: "five_hour", WindowMode: "fixed", ModelScopeKind: "all",
				ScopeFingerprint: "all::", ContentHash: "h-a-c1-1", Source: "response_header",
				ObservedAtMS: c1Start + 1000, BoundaryAccuracy: "exact",
				CycleStartMS: new(c1Start), CycleEndMS: new(c1End), DurationSeconds: &durSec,
				RemainingPercent: new(100.0), UsedPercent: new(0.0), CreatedAtMS: c1Start + 1000,
			}},
		},
		{
			Observation: model.AccountQuotaObservation{
				ObservationHash:   "obs-a-c1-2",
				AccountKey:        keyA,
				Provider:          "codex",
				Source:            "response_header",
				InventoryScopeKey: "codex",
				InventoryMode:     "partial",
				ObservedAtMS:      c1Start + 60_000,
				WindowCount:       1,
				CreatedAtMS:       c1Start + 60_000,
			},
			Snapshots: []model.AccountQuotaSnapshot{{
				AccountKey: keyA, Provider: "codex", ProviderWindowID: "five-hour", WindowLabel: "5h Window",
				WindowKind: "five_hour", WindowMode: "fixed", ModelScopeKind: "all",
				ScopeFingerprint: "all::", ContentHash: "h-a-c1-2", Source: "response_header",
				ObservedAtMS: c1Start + 60_000, BoundaryAccuracy: "exact",
				CycleStartMS: new(c1Start), CycleEndMS: new(c1End), DurationSeconds: &durSec,
				RemainingPercent: new(99.0), UsedPercent: new(1.0), CreatedAtMS: c1Start + 60_000,
			}},
		},
		{
			Observation: model.AccountQuotaObservation{
				ObservationHash:   "obs-a-c2-1",
				AccountKey:        keyA,
				Provider:          "codex",
				Source:            "response_header",
				InventoryScopeKey: "codex",
				InventoryMode:     "partial",
				ObservedAtMS:      c2Start + 1000,
				WindowCount:       1,
				CreatedAtMS:       c2Start + 1000,
			},
			Snapshots: []model.AccountQuotaSnapshot{{
				AccountKey: keyA, Provider: "codex", ProviderWindowID: "five-hour", WindowLabel: "5h Window",
				WindowKind: "five_hour", WindowMode: "fixed", ModelScopeKind: "all",
				ScopeFingerprint: "all::", ContentHash: "h-a-c2-1", Source: "response_header",
				ObservedAtMS: c2Start + 1000, BoundaryAccuracy: "exact",
				CycleStartMS: new(c2Start), CycleEndMS: new(c2End), DurationSeconds: &durSec,
				RemainingPercent: new(100.0), UsedPercent: new(0.0), CreatedAtMS: c2Start + 1000,
			}},
		},
		{
			Observation: model.AccountQuotaObservation{
				ObservationHash:   "obs-a-c2-2",
				AccountKey:        keyA,
				Provider:          "codex",
				Source:            "response_header",
				InventoryScopeKey: "codex",
				InventoryMode:     "partial",
				ObservedAtMS:      c2Start + 60_000,
				WindowCount:       1,
				CreatedAtMS:       c2Start + 60_000,
			},
			Snapshots: []model.AccountQuotaSnapshot{{
				AccountKey: keyA, Provider: "codex", ProviderWindowID: "five-hour", WindowLabel: "5h Window",
				WindowKind: "five_hour", WindowMode: "fixed", ModelScopeKind: "all",
				ScopeFingerprint: "all::", ContentHash: "h-a-c2-2", Source: "response_header",
				ObservedAtMS: c2Start + 60_000, BoundaryAccuracy: "exact",
				CycleStartMS: new(c2Start), CycleEndMS: new(c2End), DurationSeconds: &durSec,
				RemainingPercent: new(97.0), UsedPercent: new(3.0), CreatedAtMS: c2Start + 60_000,
			}},
		},
		{
			Observation: model.AccountQuotaObservation{
				ObservationHash:   "obs-b-c1",
				AccountKey:        keyB,
				Provider:          "codex",
				Source:            "response_header",
				InventoryScopeKey: "codex",
				InventoryMode:     "partial",
				ObservedAtMS:      c2Start + 1000,
				WindowCount:       1,
				CreatedAtMS:       c2Start + 1000,
			},
			Snapshots: []model.AccountQuotaSnapshot{{
				AccountKey: keyB, Provider: "codex", ProviderWindowID: "five-hour", WindowLabel: "5h Window",
				WindowKind: "five_hour", WindowMode: "fixed", ModelScopeKind: "all",
				ScopeFingerprint: "all::", ContentHash: "h-b-c1", Source: "response_header",
				ObservedAtMS: c2Start + 1000, BoundaryAccuracy: "exact",
				CycleStartMS: new(c2Start), CycleEndMS: new(c2End), DurationSeconds: &durSec,
				RemainingPercent: new(100.0), UsedPercent: new(0.0), CreatedAtMS: c2Start + 1000,
			}},
		},
	}
	if err := st.QuotaSnapshots.InsertObservationWrites(ctx, writes); err != nil {
		t.Fatalf("InsertObservationWrites: %v", err)
	}

	insertEvent := func(hash string, ts int64, totalTok int64, acct QuotaHistoryAccountTarget) {
		t.Helper()
		_, err := st.SQLDB().ExecContext(ctx, `insert into usage_events (
			event_hash, timestamp, timestamp_ms, provider, model, requested_model, resolved_model,
			auth_file_snapshot, auth_index, auth_provider_snapshot, account_snapshot,
			input_tokens, normalized_total_input_tokens, output_tokens, total_tokens, failed, created_at_ms
		) values (?, ?, ?, 'codex', 'gpt-5', 'gpt-5', 'gpt-5', ?, ?, ?, ?, ?, ?, 0, ?, 0, ?)`,
			hash, time.UnixMilli(ts).UTC().Format(time.RFC3339), ts,
			acct.AuthFileSnapshot, acct.AuthIndex, acct.AuthProviderSnapshot, acct.AccountSnapshot,
			totalTok, totalTok, totalTok, ts)
		if err != nil {
			t.Fatalf("insert usage_events: %v", err)
		}
	}
	insertEvent("ev-c1-1", c1Start+30_000, 400_000, acctA)
	insertEvent("ev-c2-1", c2Start+30_000, 1_200_000, acctA)

	svc := New(st)

	// Page 1 with limit=1 must return Cycle 2 + adjacent comparison to Cycle 1 + NextCursor.
	p1, err := svc.QuotaHistory(ctx, QuotaHistoryRequest{
		Account:  acctA,
		Provider: "codex",
		Days:     7,
		Limit:    1,
	})
	if err != nil {
		t.Fatalf("QuotaHistory p1: %v", err)
	}
	if p1.ScopeDisclaimer != quotaScopeDisclaimerInstance {
		t.Fatalf("scope_disclaimer = %q, want %q", p1.ScopeDisclaimer, quotaScopeDisclaimerInstance)
	}
	if len(p1.Cycles) != 1 || !p1.HasMore || p1.NextCursor == "" {
		t.Fatalf("p1 pagination = (len=%d, hasMore=%v, cursor=%q), want (1, true, non-empty)", len(p1.Cycles), p1.HasMore, p1.NextCursor)
	}
	c2Item := p1.Cycles[0]
	if c2Item.Usage.TotalTokens != 1_200_000 {
		t.Fatalf("c2 tokens = %d, want 1200000", c2Item.Usage.TotalTokens)
	}
	if c2Item.AdjacentComparison == nil || c2Item.AdjacentComparison.PreviousTotalTokens != 400_000 || c2Item.AdjacentComparison.TokensDelta != 800_000 {
		t.Fatalf("c2 adjacent comparison = %+v, want prev=400k delta=+800k", c2Item.AdjacentComparison)
	}
	if p1.Detail == nil || p1.Detail.Yield.TokensPerPP == nil || math.Abs(*p1.Detail.Yield.TokensPerPP-400_000) > 1e-3 {
		t.Fatalf("c2 detail yield = %+v, want 400k/pp", p1.Detail)
	}

	// Page 2 via cursor returns Cycle 1 cleanly with zero duplicates.
	p2, err := svc.QuotaHistory(ctx, QuotaHistoryRequest{
		Account:  acctA,
		Provider: "codex",
		Days:     7,
		Limit:    1,
		Cursor:   p1.NextCursor,
	})
	if err != nil {
		t.Fatalf("QuotaHistory p2: %v", err)
	}
	if len(p2.Cycles) != 1 || p2.Cycles[0].CycleID == c2Item.CycleID || p2.HasMore {
		t.Fatalf("p2 = (len=%d, id=%d vs %d, hasMore=%v), want distinct cycle and hasMore=false",
			len(p2.Cycles), p2.Cycles[0].CycleID, c2Item.CycleID, p2.HasMore)
	}
	c1ID := p2.Cycles[0].CycleID

	// Late-arriving event inserted into Cycle 1 updates ONLY Cycle 1; Cycle 2 stays unchanged.
	insertEvent("ev-c1-late", c1Start+45_000, 200_000, acctA)
	afterLateC1, err := svc.QuotaHistory(ctx, QuotaHistoryRequest{
		Account:       acctA,
		Provider:      "codex",
		Days:          7,
		DetailCycleID: c1ID,
	})
	if err != nil {
		t.Fatalf("QuotaHistory after late event c1: %v", err)
	}
	if afterLateC1.Detail == nil || afterLateC1.Detail.Yield.TokensPerPP == nil || math.Abs(*afterLateC1.Detail.Yield.TokensPerPP-600_000) > 1e-3 {
		t.Fatalf("c1 after late event = %+v, want 600k/pp", afterLateC1.Detail)
	}
	for _, cyc := range afterLateC1.Cycles {
		if cyc.CycleID == c2Item.CycleID && cyc.Usage.TotalTokens != 1_200_000 {
			t.Fatalf("cycle 2 mutated by cycle 1 late event: got %d, want 1200000", cyc.Usage.TotalTokens)
		}
	}

	// Cross-account isolation: Account B requesting Account A's cycle ID must NOT receive Account A's detail.
	isoResp, err := svc.QuotaHistory(ctx, QuotaHistoryRequest{
		Account:       acctB,
		Provider:      "codex",
		Days:          7,
		DetailCycleID: c1ID,
	})
	if err != nil {
		t.Fatalf("QuotaHistory isolation: %v", err)
	}
	if isoResp.Detail != nil {
		t.Fatalf("cross-account isolation violated: account B got detail %+v for account A cycle %d", isoResp.Detail, c1ID)
	}
}

// Regression tests covering P1 #1–#8 and P2 #3–#4.
func TestServiceQuotaHistoryReviewRegressions(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "quota-history-reg.sqlite"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	svc := New(st)
	now := time.Now().UTC().Truncate(time.Minute)
	cStart := now.Add(-10 * time.Hour).UnixMilli()
	cSchedEnd := now.Add(-5 * time.Hour).UnixMilli()
	durSec := int64(5 * 3600)

	// Partial rate card: prompt configured ($2), completion NOT configured (must not fake $0 on output tokens).
	// Explicit free model: both prompt & completion configured as $0 (must remain priced at $0).
	if err := st.SaveModelPrices(ctx, map[string]store.ModelPrice{
		"partial-model": {
			Prompt:               2.0,
			PromptConfigured:     true,
			Completion:           0,
			CompletionConfigured: false,
		},
		"free-model": {
			Prompt:               0,
			PromptConfigured:     true,
			Completion:           0,
			CompletionConfigured: true,
		},
	}); err != nil {
		t.Fatalf("SaveModelPrices: %v", err)
	}

	// 1. P1 #1: Reused auth_file across two Codex workspaces must FAIL CLOSED on weak lookup,
	// and a strong identity with no windows must NEVER fall back to another credential's detail_cycle_id.
	acctWS1 := QuotaHistoryAccountTarget{
		AuthFileSnapshot:      "shared-codex.json",
		AuthIndex:             "idx-shared",
		AuthProviderSnapshot:  "codex",
		AuthAccountIDSnapshot: "ws-1",
		AccountSnapshot:       "alice@example.com",
	}
	acctWS2 := QuotaHistoryAccountTarget{
		AuthFileSnapshot:      "shared-codex.json",
		AuthIndex:             "idx-shared",
		AuthProviderSnapshot:  "codex",
		AuthAccountIDSnapshot: "ws-2",
		AccountSnapshot:       "bob@example.com",
	}
	keyWS1, _ := usageidentity.AccountKey(usageidentity.Fields{
		AuthFileSnapshot:      acctWS1.AuthFileSnapshot,
		AuthIndex:             acctWS1.AuthIndex,
		AuthProviderSnapshot:  acctWS1.AuthProviderSnapshot,
		AuthAccountIDSnapshot: acctWS1.AuthAccountIDSnapshot,
		AccountSnapshot:       acctWS1.AccountSnapshot,
	})
	mkObs := func(hash, key, source, scopeKey string, obsMS int64, snap model.AccountQuotaSnapshot) model.AccountQuotaObservationWrite {
		return model.AccountQuotaObservationWrite{
			Observation: model.AccountQuotaObservation{
				ObservationHash:   hash,
				AccountKey:        key,
				Provider:          snap.Provider,
				Source:            source,
				InventoryScopeKey: scopeKey,
				InventoryMode:     "partial",
				ObservedAtMS:      obsMS,
				WindowCount:       1,
				CreatedAtMS:       obsMS,
			},
			Snapshots: []model.AccountQuotaSnapshot{snap},
		}
	}

	if err := st.QuotaSnapshots.InsertObservationWrites(ctx, []model.AccountQuotaObservationWrite{
		mkObs("reg-ws1-5h-1", keyWS1, "response_header", "codex:primary", cStart+10_000, model.AccountQuotaSnapshot{
			AccountKey:       keyWS1,
			Provider:         "codex",
			ProviderWindowID: "five-hour",
			WindowLabel:      "5h",
			WindowKind:       "five_hour",
			WindowMode:       "fixed",
			ModelScopeKind:   "all",
			Source:           "response_header",
			ObservedAtMS:     cStart + 10_000,
			BoundaryAccuracy: "exact",
			CycleStartMS:     &cStart,
			CycleEndMS:       &cSchedEnd,
			DurationSeconds:  &durSec,
			RemainingPercent: new(100.0),
		}),
		mkObs("reg-ws1-5h-2", keyWS1, "response_header", "codex:primary", cStart+60_000, model.AccountQuotaSnapshot{
			AccountKey:       keyWS1,
			Provider:         "codex",
			ProviderWindowID: "five-hour",
			WindowLabel:      "5h",
			WindowKind:       "five_hour",
			WindowMode:       "fixed",
			ModelScopeKind:   "all",
			Source:           "response_header",
			ObservedAtMS:     cStart + 60_000,
			BoundaryAccuracy: "exact",
			CycleStartMS:     &cStart,
			CycleEndMS:       &cSchedEnd,
			DurationSeconds:  &durSec,
			RemainingPercent: new(98.0),
		}),
		// P1 #6: Incomplete code_review feature scope on WS1
		mkObs("reg-ws1-cr-1", keyWS1, "api_query", "codex:code_review", cStart+10_000, model.AccountQuotaSnapshot{
			AccountKey:       keyWS1,
			Provider:         "codex",
			ProviderWindowID: "code-review-weekly",
			WindowLabel:      "Code Review",
			WindowKind:       "weekly",
			WindowMode:       "fixed",
			ModelScopeKind:   "feature",
			ModelScopeKey:    "code_review",
			Source:           "api_query",
			ObservedAtMS:     cStart + 10_000,
			BoundaryAccuracy: "exact",
			CycleStartMS:     &cStart,
			CycleEndMS:       &cSchedEnd,
			DurationSeconds:  &durSec,
			RemainingPercent: new(100.0),
		}),
		mkObs("reg-ws1-cr-2", keyWS1, "api_query", "codex:code_review", cStart+60_000, model.AccountQuotaSnapshot{
			AccountKey:       keyWS1,
			Provider:         "codex",
			ProviderWindowID: "code-review-weekly",
			WindowLabel:      "Code Review",
			WindowKind:       "weekly",
			WindowMode:       "fixed",
			ModelScopeKind:   "feature",
			ModelScopeKey:    "code_review",
			Source:           "api_query",
			ObservedAtMS:     cStart + 60_000,
			BoundaryAccuracy: "exact",
			CycleStartMS:     &cStart,
			CycleEndMS:       &cSchedEnd,
			DurationSeconds:  &durSec,
			RemainingPercent: new(95.0),
		}),
	}); err != nil {
		t.Fatalf("InsertObservationWrites: %v", err)
	}

	insertRegEvent := func(hash string, ts int64, provider, modelName string, inTok, outTok, totTok int64, acct QuotaHistoryAccountTarget) {
		t.Helper()
		if _, err := st.SQLDB().ExecContext(ctx, `insert into usage_events (
			event_hash, timestamp, timestamp_ms, provider, model, requested_model, resolved_model,
			auth_file_snapshot, auth_index, auth_provider_snapshot, auth_account_id_snapshot, account_snapshot,
			input_tokens, normalized_total_input_tokens, output_tokens, total_tokens, failed, created_at_ms
		) values (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?)`,
			hash, time.UnixMilli(ts).UTC().Format(time.RFC3339), ts, provider, modelName, modelName, modelName,
			acct.AuthFileSnapshot, acct.AuthIndex, acct.AuthProviderSnapshot, acct.AuthAccountIDSnapshot, acct.AccountSnapshot,
			inTok, inTok, outTok, totTok, ts); err != nil {
			t.Fatalf("insert usage_events(%s): %v", hash, err)
		}
	}
	// Inside WS1 cycle, output-only on partial-model (CompletionConfigured=false -> MUST NOT be priced as $0)
	insertRegEvent("reg-ws1-partial", cStart+30_000, "codex", "partial-model", 0, 50_000, 50_000, acctWS1)
	// Inside WS1 cycle, explicit free-model (PromptConfigured=true, CompletionConfigured=true at $0 -> priced $0)
	insertRegEvent("reg-ws1-free", cStart+40_000, "codex", "free-model", 20_000, 10_000, 30_000, acctWS1)
	// P1 #5: Event AFTER cSchedEnd (expired active cycle with no actual_end_ms must NOT sweep this!)
	insertRegEvent("reg-ws1-post-sched", cSchedEnd+30*60_000, "codex", "free-model", 999_000, 0, 999_000, acctWS1)
	// WS2 event sharing physical shared-codex.json (no quota windows for WS2)
	insertRegEvent("reg-ws2-shared", cStart+50_000, "codex", "free-model", 100_000, 0, 100_000, acctWS2)

	// Fetch WS1 main window: verify P1 #5 (post-scheduled-end event excluded) and P1 #7 (partial price -> partial coverage, no fake $0).
	ws1Resp, err := svc.QuotaHistory(ctx, QuotaHistoryRequest{
		Account:          acctWS1,
		Provider:         "codex",
		ProviderWindowID: "five-hour",
		Days:             7,
	})
	if err != nil {
		t.Fatalf("ws1 QuotaHistory: %v", err)
	}
	if len(ws1Resp.Cycles) != 1 || ws1Resp.Detail == nil {
		t.Fatalf("ws1 cycles=%d detail=%v, want 1 cycle with detail", len(ws1Resp.Cycles), ws1Resp.Detail)
	}
	ws1Cycle := ws1Resp.Cycles[0]
	if ws1Cycle.EffectiveEndMS != cSchedEnd {
		t.Fatalf("P1 #5 effective_end_ms=%d, want scheduled_end_ms=%d", ws1Cycle.EffectiveEndMS, cSchedEnd)
	}
	if ws1Cycle.Usage.Requests != 2 || ws1Cycle.Usage.TotalTokens != 80_000 {
		t.Fatalf("P1 #5 list usage = %+v, want 2 req / 80k tok (post-sched excluded)", ws1Cycle.Usage)
	}
	if ws1Resp.Detail.CycleObserved.Requests != 2 || ws1Resp.Detail.CycleObserved.TotalTokens != 80_000 {
		t.Fatalf("P1 #5 detail usage = %+v, want 2 req / 80k tok", ws1Resp.Detail.CycleObserved)
	}
	if ws1Cycle.Usage.CostCoverage != "partial" || ws1Cycle.Usage.CostUSD != nil {
		t.Fatalf("P1 #7 list cost = (%v, %q), want (nil, partial)", ws1Cycle.Usage.CostUSD, ws1Cycle.Usage.CostCoverage)
	}
	if ws1Resp.Detail.Yield.CostCoverage != "partial" || ws1Resp.Detail.Yield.CostPerPP != nil {
		t.Fatalf("P1 #7 detail yield cost = (%v, %q), want (nil, partial)", ws1Resp.Detail.Yield.CostPerPP, ws1Resp.Detail.Yield.CostCoverage)
	}

	// Verify P1 #1a: Strong WS2 identity requesting WS1's detail_cycle_id must return zero windows and nil detail.
	ws2Resp, err := svc.QuotaHistory(ctx, QuotaHistoryRequest{
		Account:       acctWS2,
		Provider:      "codex",
		Days:          7,
		DetailCycleID: ws1Cycle.CycleID,
	})
	if err != nil {
		t.Fatalf("ws2 QuotaHistory: %v", err)
	}
	if len(ws2Resp.Windows) != 0 || ws2Resp.Detail != nil {
		t.Fatalf("P1 #1 strong identity leaked another credential: windows=%d detail=%v", len(ws2Resp.Windows), ws2Resp.Detail)
	}

	// Verify P1 #1b: Weak physical lookup on reused shared-codex.json must FAIL CLOSED (ambiguous across WS1 & WS2).
	weakResp, err := svc.QuotaHistory(ctx, QuotaHistoryRequest{
		Account: QuotaHistoryAccountTarget{
			AuthFileSnapshot:     "shared-codex.json",
			AuthIndex:            "idx-shared",
			AuthProviderSnapshot: "codex",
		},
		Provider:      "codex",
		Days:          7,
		DetailCycleID: ws1Cycle.CycleID,
	})
	if err != nil {
		t.Fatalf("weak QuotaHistory: %v", err)
	}
	if len(weakResp.Windows) != 0 || weakResp.Detail != nil {
		t.Fatalf("P1 #1 reused physical file must fail closed: windows=%d detail=%v", len(weakResp.Windows), weakResp.Detail)
	}

	// Verify P1 #6: Code Review feature scope must mark scope_match_status="unmatched" and yield ineligible ("scope_unattributable").
	crResp, err := svc.QuotaHistory(ctx, QuotaHistoryRequest{
		Account:          acctWS1,
		Provider:         "codex",
		ProviderWindowID: "code-review-weekly",
		ModelScopeKey:    "code_review",
		Days:             7,
	})
	if err != nil {
		t.Fatalf("code_review QuotaHistory: %v", err)
	}
	if len(crResp.Cycles) != 1 || crResp.Detail == nil {
		t.Fatalf("code_review cycles=%d detail=%v, want 1", len(crResp.Cycles), crResp.Detail)
	}
	if crResp.Cycles[0].ScopeMatchStatus != "unmatched" {
		t.Fatalf("P1 #6 scope_match_status = %q, want unmatched", crResp.Cycles[0].ScopeMatchStatus)
	}
	if crResp.Detail.Yield.Eligible || crResp.Detail.Yield.IneligibleReason != "scope_unattributable" || crResp.Detail.Yield.TokensPerPP != nil {
		t.Fatalf("P1 #6 unattributable scope yield = %+v, want ineligible(scope_unattributable)", crResp.Detail.Yield)
	}

	// Verify P2 #3: Explicit mismatched model_scope_key returns explicit no-match (SelectedWindowID=0, empty cycles) instead of substituting another window.
	noMatchResp, err := svc.QuotaHistory(ctx, QuotaHistoryRequest{
		Account:          acctWS1,
		Provider:         "codex",
		ProviderWindowID: "five-hour",
		ModelScopeKey:    "nonexistent_scope",
		Days:             7,
	})
	if err != nil {
		t.Fatalf("noMatch QuotaHistory: %v", err)
	}
	if noMatchResp.SelectedWindowID != 0 || len(noMatchResp.Cycles) != 0 || noMatchResp.Detail != nil {
		t.Fatalf("P2 #3 explicit no-match substituted window=%d cycles=%d", noMatchResp.SelectedWindowID, len(noMatchResp.Cycles))
	}
	if len(noMatchResp.Windows) != 2 {
		t.Fatalf("P2 #3 windows dropdown must remain populated: got %d, want 2", len(noMatchResp.Windows))
	}

	// Verify P1 #8: Updating actual_start_ms between page 1 and page 2 never skips or duplicates cycles.
	cNewerStart := cSchedEnd
	cNewerEnd := now.UnixMilli()
	if err := st.QuotaSnapshots.InsertObservationWrites(ctx, []model.AccountQuotaObservationWrite{
		mkObs("reg-ws1-5h-newer", keyWS1, "response_header", "codex:primary", cNewerStart+10_000, model.AccountQuotaSnapshot{
			AccountKey:       keyWS1,
			Provider:         "codex",
			ProviderWindowID: "five-hour",
			WindowLabel:      "5h",
			WindowKind:       "five_hour",
			WindowMode:       "fixed",
			ModelScopeKind:   "all",
			Source:           "response_header",
			ObservedAtMS:     cNewerStart + 10_000,
			BoundaryAccuracy: "exact",
			CycleStartMS:     &cNewerStart,
			CycleEndMS:       &cNewerEnd,
			DurationSeconds:  &durSec,
			RemainingPercent: new(100.0),
		}),
	}); err != nil {
		t.Fatalf("insert second cycle: %v", err)
	}
	p1, err := svc.QuotaHistory(ctx, QuotaHistoryRequest{
		Account:          acctWS1,
		Provider:         "codex",
		ProviderWindowID: "five-hour",
		Days:             7,
		Limit:            1,
	})
	if err != nil || !p1.HasMore || p1.NextCursor == "" || len(p1.Cycles) != 1 {
		t.Fatalf("P1 #8 page 1 failed: err=%v hasMore=%v cursor=%q len=%d", err, p1.HasMore, p1.NextCursor, len(p1.Cycles))
	}
	// Mutate actual_start_ms of page 1's cycle backward to simulate live lifecycle backfill.
	if _, err := st.SQLDB().ExecContext(ctx, `update account_quota_cycles set actual_start_ms = actual_start_ms - 100000 where id = ?`, p1.Cycles[0].CycleID); err != nil {
		t.Fatalf("mutate actual_start_ms: %v", err)
	}
	p2, err := svc.QuotaHistory(ctx, QuotaHistoryRequest{
		Account:          acctWS1,
		Provider:         "codex",
		ProviderWindowID: "five-hour",
		Days:             7,
		Limit:            1,
		Cursor:           p1.NextCursor,
	})
	if err != nil || len(p2.Cycles) != 1 {
		t.Fatalf("P1 #8 page 2 failed: err=%v len=%d", err, len(p2.Cycles))
	}
	if p2.Cycles[0].CycleID == p1.Cycles[0].CycleID {
		t.Fatalf("P1 #8 page 2 duplicated cycle %d after actual_start_ms mutation", p1.Cycles[0].CycleID)
	}
	if p2.FromMS != p1.FromMS || p2.ToMS != p1.ToMS {
		t.Fatalf("P1 #8 cursor did not pin [from_ms, to_ms): p1=[%d,%d) p2=[%d,%d)", p1.FromMS, p1.ToMS, p2.FromMS, p2.ToMS)
	}

	// Verify P1 #3 & P2-4: Projection coverage boundary — populate projection via real catch-up,
	// pin coverage_event_id=1 on the actual rollup_name (usagemonitoring.ProjectionRollupName),
	// and assert rowsAffected==1 so the split is genuinely exercised.
	if _, err := st.CatchUpUsageMonitoringProjection(ctx, 100, now.UnixMilli()); err != nil {
		t.Fatalf("CatchUpUsageMonitoringProjection: %v", err)
	}
	resExec, err := st.SQLDB().ExecContext(ctx, `
		update usage_monitoring_rollup_state
		set coverage_event_id = 1
		where rollup_name = ?
	`, usagemonitoring.ProjectionRollupName)
	if err != nil {
		t.Fatalf("pin coverage_event_id: %v", err)
	}
	if affected, _ := resExec.RowsAffected(); affected != 1 {
		t.Fatalf("expected 1 rollup state row updated for %q, got %d", usagemonitoring.ProjectionRollupName, affected)
	}
	recheck, err := svc.QuotaHistory(ctx, QuotaHistoryRequest{
		Account:          acctWS1,
		Provider:         "codex",
		ProviderWindowID: "five-hour",
		Days:             7,
		DetailCycleID:    ws1Cycle.CycleID,
	})
	if err != nil {
		t.Fatalf("recheck with projection: %v", err)
	}
	if recheck.Detail == nil || recheck.Detail.CycleObserved.Requests != 2 || recheck.Detail.CycleObserved.TotalTokens != 80_000 {
		t.Fatalf("P1 #3 projection+raw double-counted or skipped: %+v", recheck.Detail)
	}
}

// P1 #2 regression: ancestor-owned cycles, snapshots, and events must strictly respect
// the lineage link's [valid_from_ms, valid_until_ms] cutoff in both list and detail paths.
func TestServiceQuotaHistoryAncestorCutoffAndCodexLegacyEvidence(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "quota-history-ancestor.sqlite"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC().Truncate(time.Minute)
	cStart := now.Add(-10 * time.Hour).UnixMilli()
	cCutoff := now.Add(-8 * time.Hour).UnixMilli()
	cEnd := now.Add(-5 * time.Hour).UnixMilli()
	cAfterCutoffStart := now.Add(-4 * time.Hour).UnixMilli()
	cAfterCutoffEnd := now.Add(-1 * time.Hour).UnixMilli()
	durSec := int64(5 * 3600)

	cred := lineageFixtureCredential{
		provider: "antigravity",
		oldFile:  "ag-old.json",
		oldIndex: "idx-old",
		newFile:  "ag-new.json",
		newIndex: "idx-new",
		account:  "ag@example.com",
	}
	seedMonitoringLink(t, st, cred.link(cStart-3600_000, cCutoff))

	oldKey, _ := usageidentity.AccountKey(usageidentity.Fields{
		AuthFileSnapshot:     cred.oldFile,
		AuthIndex:            cred.oldIndex,
		AuthProviderSnapshot: cred.provider,
		AccountSnapshot:      cred.account,
	})
	newAcct := QuotaHistoryAccountTarget{
		AuthFileSnapshot:     cred.newFile,
		AuthIndex:            cred.newIndex,
		AuthProviderSnapshot: cred.provider,
		AccountSnapshot:      cred.account,
	}

	mkObs := func(hash, key string, obsMS, startMS, endMS int64, rem float64) model.AccountQuotaObservationWrite {
		return model.AccountQuotaObservationWrite{
			Observation: model.AccountQuotaObservation{
				ObservationHash:   hash,
				AccountKey:        key,
				Provider:          cred.provider,
				Source:            "api_query",
				InventoryScopeKey: "antigravity",
				InventoryMode:     "partial",
				ObservedAtMS:      obsMS,
				WindowCount:       1,
				CreatedAtMS:       obsMS,
			},
			Snapshots: []model.AccountQuotaSnapshot{{
				AccountKey:       key,
				Provider:         cred.provider,
				ProviderWindowID: "gemini-pro",
				WindowLabel:      "Gemini Pro",
				WindowKind:       "five_hour",
				WindowMode:       "fixed",
				ModelScopeKind:   "all",
				Source:           "api_query",
				ObservedAtMS:     obsMS,
				BoundaryAccuracy: "exact",
				CycleStartMS:     &startMS,
				CycleEndMS:       &endMS,
				DurationSeconds:  &durSec,
				RemainingPercent: new(rem),
			}},
		}
	}

	if err := st.QuotaSnapshots.InsertObservationWrites(ctx, []model.AccountQuotaObservationWrite{
		mkObs("anc-c1-1", oldKey, cStart+10_000, cStart, cEnd, 100.0),
		mkObs("anc-c1-2", oldKey, cStart+60_000, cStart, cEnd, 98.0),
		mkObs("anc-c1-after", oldKey, cCutoff+60_000, cStart, cEnd, 90.0),
		mkObs("anc-c2-after", oldKey, cAfterCutoffStart+10_000, cAfterCutoffStart, cAfterCutoffEnd, 100.0),
	}); err != nil {
		t.Fatalf("InsertObservationWrites: %v", err)
	}

	for _, ev := range []struct {
		hash string
		ts   int64
		tok  int64
	}{
		{hash: "anc-ev-in", ts: cStart + 30_000, tok: 25_000},
		{hash: "anc-ev-out", ts: cCutoff + 30_000, tok: 777_000},
	} {
		if _, err := st.SQLDB().ExecContext(ctx, `insert into usage_events (
			event_hash, timestamp, timestamp_ms, provider, model, requested_model, resolved_model,
			auth_file_snapshot, auth_index, auth_provider_snapshot, account_snapshot,
			input_tokens, normalized_total_input_tokens, output_tokens, total_tokens, failed, created_at_ms
		) values (?, ?, ?, ?, 'gemini-2.5-pro', 'gemini-2.5-pro', 'gemini-2.5-pro', ?, ?, ?, ?, ?, ?, 0, ?, 0, ?)`,
			ev.hash, time.UnixMilli(ev.ts).UTC().Format(time.RFC3339), ev.ts, cred.provider,
			cred.oldFile, cred.oldIndex, cred.provider, cred.account,
			ev.tok, ev.tok, ev.tok, ev.ts); err != nil {
			t.Fatalf("insert ancestor event(%s): %v", ev.hash, err)
		}
	}

	svc := New(st)
	resp, err := svc.QuotaHistory(ctx, QuotaHistoryRequest{
		Account:  newAcct,
		Provider: cred.provider,
		Days:     7,
	})
	if err != nil {
		t.Fatalf("QuotaHistory: %v", err)
	}
	if len(resp.Cycles) != 1 {
		t.Fatalf("P1 #2 ancestor cycles = %d, want 1 (post-cutoff cycle must be excluded)", len(resp.Cycles))
	}
	c := resp.Cycles[0]
	if c.Usage.Requests != 1 || c.Usage.TotalTokens != 25_000 {
		t.Fatalf("P1 #2 list usage leaked post-cutoff ancestor event: %+v", c.Usage)
	}
	if c.SnapshotCount != 2 {
		t.Fatalf("P1 #2 list snapshot count = %d, want 2 (post-cutoff snapshot must be excluded)", c.SnapshotCount)
	}
	if resp.Detail == nil {
		t.Fatal("expected detail for ancestor cycle")
	}
	if resp.Detail.CycleObserved.Requests != 1 || resp.Detail.CycleObserved.TotalTokens != 25_000 {
		t.Fatalf("P1 #2 detail usage leaked post-cutoff ancestor event: %+v", resp.Detail.CycleObserved)
	}
	if resp.Detail.SnapshotCount != 2 {
		t.Fatalf("P1 #2 detail snapshot count = %d, want 2 (post-cutoff snapshot must be excluded)", resp.Detail.SnapshotCount)
	}
	if c.Usage.TotalTokens != resp.Detail.CycleObserved.TotalTokens {
		t.Fatalf("P1 #2 list vs detail mismatch: list=%d detail=%d", c.Usage.TotalTokens, resp.Detail.CycleObserved.TotalTokens)
	}

	var hiddenCycleID int64
	if err := st.SQLDB().QueryRowContext(ctx, `select id from account_quota_cycles where actual_start_ms = ?`, cAfterCutoffStart).Scan(&hiddenCycleID); err != nil {
		t.Fatalf("find hidden cycle id: %v", err)
	}
	blocked, err := svc.QuotaHistory(ctx, QuotaHistoryRequest{
		Account:       newAcct,
		Provider:      cred.provider,
		Days:          7,
		DetailCycleID: hiddenCycleID,
	})
	if err != nil {
		t.Fatalf("QuotaHistory blocked detail_cycle_id: %v", err)
	}
	if blocked.Detail != nil {
		t.Fatalf("P1 #2 post-cutoff ancestor cycle was exposed via detail_cycle_id: %+v", blocked.Detail)
	}
}

// Round-2 regression suite covering B1–B6 and P2-3:
// - B1: Existing physical-key window on reused file still fails closed for weak & workspace-only callers.
// - B2: Disjoint ancestor eras do not bridge snapshots across the gap.
// - B3: Out-of-cycle observations past scheduled_end_ms and empty cycle intervals do not emit valid yield.
// - B4: Invalid family scope with empty key/models stays incomplete/unattributable (never account-wide all).
// - B5: GPT-5.6 legacy cached_tokens without legacy Cache rate never fakes $0; mixed partial list/detail agree.
// - B6: Mutating an unseen cycle across the pinned range boundary between page 1 and page 2 keeps membership immutable.
// - P2-3: Legacy Codex Main (all) window matches explicit card hint model_scope_key="codex_main".
func TestServiceQuotaHistoryRound2Regressions(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "quota-history-r2.sqlite"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC().Truncate(time.Minute)
	cStart := now.Add(-12 * time.Hour).UnixMilli()
	cSchedEnd := now.Add(-7 * time.Hour).UnixMilli()
	durSec := int64(5 * 3600)

	// B5a: GPT-5.6 legacy cached_tokens with Cache=0 (only CacheRead configured/enriched) must NOT return complete=true ($0).
	gpt56Prices := map[string]model.ModelPrice{
		"gpt-5.6": {
			Prompt:               2.5,
			PromptConfigured:     true,
			Completion:           10.0,
			CompletionConfigured: true,
			CacheRead:            0.25,
			CacheReadConfigured:  true,
			Cache:                0, // legacy Cache rate NOT set
		},
	}
	if cost, complete := pricing.CostForModelCandidatesWithServiceTierComplete(
		[]string{"gpt-5.6"},
		"",
		pricing.ModelTokens{InputTokens: 100_000, CachedTokens: 100_000},
		gpt56Prices,
	); complete || cost != 0 {
		t.Fatalf("B5 legacy cached_tokens without legacy Cache rate must not be marked complete: cost=%v complete=%v", cost, complete)
	}

	// B2: ResolveObservedRangesForCycle preserves disjoint intervals instead of bridging gaps.
	f1, u1 := int64(1000), int64(2000)
	f2, u2 := int64(5000), int64(6000)
	capEnd := int64(7000)
	disjointRanges, denyAll := quotasnapshotrepo.ResolveObservedRangesForCycle([]quotasnapshotrepo.HistoryAccountScope{
		{AccountKey: "anc-k", ValidFromMS: &f1, ValidUntilMS: &u1},
		{AccountKey: "anc-k", ValidFromMS: &f2, ValidUntilMS: &u2},
	}, "anc-k", 500, &capEnd, false)
	if denyAll || len(disjointRanges) != 2 {
		t.Fatalf("B2 disjoint ancestor eras collapsed: deny=%v ranges=%+v", denyAll, disjointRanges)
	}
	if *disjointRanges[0].FromMS != 1000 || *disjointRanges[0].UntilMS != 2000 ||
		*disjointRanges[1].FromMS != 5000 || *disjointRanges[1].UntilMS != 6000 {
		t.Fatalf("B2 unexpected disjoint ranges: %+v", disjointRanges)
	}

	// B3a: ComputeQuotaCycleYield rejects empty cycle interval and ignores snapshots past cycleEndMS.
	emptyRes := ComputeQuotaCycleYield(cStart, cStart, "closed", "exact", &durSec, []QuotaYieldSnapshotInput{
		{ID: 1, ObservedAtMS: cStart, Source: "response_header", RemainingPercent: new(100.0)},
		{ID: 2, ObservedAtMS: cStart + 1000, Source: "response_header", RemainingPercent: new(95.0)},
	}, nil)
	if emptyRes.Yield.Eligible || emptyRes.Yield.IneligibleReason != "empty_cycle_interval" || emptyRes.Yield.ValidSegmentCount != 0 {
		t.Fatalf("B3 empty cycle interval must be ineligible: %+v", emptyRes.Yield)
	}
	outOfCycleRes := ComputeQuotaCycleYield(cStart, cSchedEnd, "active", "exact", &durSec, []QuotaYieldSnapshotInput{
		{ID: 1, ObservedAtMS: cStart + 10_000, Source: "response_header", RemainingPercent: new(100.0)},
		{ID: 2, ObservedAtMS: cStart + 60_000, Source: "response_header", RemainingPercent: new(99.0)},
		// Snapshot observed AFTER cSchedEnd must not enter curve or yield drop denominator
		{ID: 3, ObservedAtMS: cSchedEnd + 60_000, Source: "response_header", RemainingPercent: new(70.0)},
	}, []QuotaYieldEventInput{
		{EventID: 1, TimestampMS: cStart + 30_000, TotalTokens: 100_000, Priced: true, CostUSD: 1.0},
	})
	if !outOfCycleRes.Yield.Eligible || math.Abs(outOfCycleRes.Yield.ValidDropPP-1.0) > 1e-6 || len(outOfCycleRes.CurvePoints) != 2 {
		t.Fatalf("B3 out-of-cycle snapshot leaked into yield: validDrop=%v points=%d", outOfCycleRes.Yield.ValidDropPP, len(outOfCycleRes.CurvePoints))
	}

	// B4: Invalid `family` scope with empty model_scope_key and empty model_ids_json must stay Complete=false.
	invalidFamily := modelScopeFromCycle(quotasnapshotrepo.HistoryCycleRecord{
		Provider:         "antigravity",
		ProviderWindowID: "mystery-family",
		WindowKind:       "five_hour",
		ModelScopeKind:   "family",
		ModelScopeKey:    "",
		ModelIDsJSON:     "",
	})
	if invalidFamily.Complete || invalidFamily.Kind == "all" {
		t.Fatalf("B4 invalid family scope promoted to complete/all: %+v", invalidFamily)
	}

	// Seed DB for B1, B5b (list vs detail partial pricing), B6 (unseen cycle boundary mutation), and P2-3 (codex_main equivalence).
	if err := st.SaveModelPrices(ctx, map[string]store.ModelPrice{
		"partial-card": {
			Prompt:               2.0,
			PromptConfigured:     true,
			Completion:           0,
			CompletionConfigured: false,
		},
	}); err != nil {
		t.Fatalf("SaveModelPrices: %v", err)
	}

	// B1: Physical file-index key already has a stored quota window, AND usage_events shows
	// the same physical file/index was reused by two distinct Codex workspaces (ws-A & ws-B).
	physKey, _ := usageidentity.LegacyAccountKey(usageidentity.Fields{
		AuthFileSnapshot:     "reused-phys.json",
		AuthIndex:            "idx-reused",
		AuthProviderSnapshot: "codex",
	})
	mkObs := func(hash, key, winID, scopeKind, scopeKey string, obsMS, startMS, endMS int64, rem float64) model.AccountQuotaObservationWrite {
		return model.AccountQuotaObservationWrite{
			Observation: model.AccountQuotaObservation{
				ObservationHash:   hash,
				AccountKey:        key,
				Provider:          "codex",
				Source:            "response_header",
				InventoryScopeKey: "codex:primary",
				InventoryMode:     "partial",
				ObservedAtMS:      obsMS,
				WindowCount:       1,
				CreatedAtMS:       obsMS,
			},
			Snapshots: []model.AccountQuotaSnapshot{{
				AccountKey:       key,
				Provider:         "codex",
				ProviderWindowID: winID,
				WindowLabel:      winID,
				WindowKind:       "five_hour",
				WindowMode:       "fixed",
				ModelScopeKind:   scopeKind,
				ModelScopeKey:    scopeKey,
				Source:           "response_header",
				ObservedAtMS:     obsMS,
				BoundaryAccuracy: "exact",
				CycleStartMS:     &startMS,
				CycleEndMS:       &endMS,
				DurationSeconds:  &durSec,
				RemainingPercent: new(rem),
			}},
		}
	}

	if err := st.QuotaSnapshots.InsertObservationWrites(ctx, []model.AccountQuotaObservationWrite{
		mkObs("b1-phys-1", physKey, "five-hour", "all", "", cStart+10_000, cStart, cSchedEnd, 100.0),
	}); err != nil {
		t.Fatalf("insert physical window: %v", err)
	}
	for _, row := range []struct {
		hash, ws, email string
		ts              int64
	}{
		{"b1-ev-a", "ws-A", "a@example.com", cStart + 20_000},
		{"b1-ev-b", "ws-B", "b@example.com", cStart + 30_000},
	} {
		if _, err := st.SQLDB().ExecContext(ctx, `insert into usage_events (
			event_hash, timestamp, timestamp_ms, provider, model, requested_model, resolved_model,
			auth_file_snapshot, auth_index, auth_provider_snapshot, auth_account_id_snapshot, account_snapshot,
			input_tokens, normalized_total_input_tokens, output_tokens, total_tokens, failed, created_at_ms
		) values (?, ?, ?, 'codex', 'gpt-5.4', 'gpt-5.4', 'gpt-5.4', 'reused-phys.json', 'idx-reused', 'codex', ?, ?, 100, 100, 0, 100, 0, ?)`,
			row.hash, time.UnixMilli(row.ts).UTC().Format(time.RFC3339), row.ts, row.ws, row.email, row.ts); err != nil {
			t.Fatalf("insert reused event: %v", err)
		}
	}

	svc := New(st)
	// B1a: Weak Codex request must STILL fail closed even though a physical-key window exists!
	b1Weak, err := svc.QuotaHistory(ctx, QuotaHistoryRequest{
		Account: QuotaHistoryAccountTarget{
			AuthFileSnapshot:     "reused-phys.json",
			AuthIndex:            "idx-reused",
			AuthProviderSnapshot: "codex",
		},
		Provider: "codex",
		Days:     7,
	})
	if err != nil {
		t.Fatalf("b1Weak: %v", err)
	}
	if len(b1Weak.Windows) != 0 || len(b1Weak.Cycles) != 0 {
		t.Fatalf("B1 weak request bypassed ambiguity check via physical window: windows=%d cycles=%d", len(b1Weak.Windows), len(b1Weak.Cycles))
	}
	// B1b: Workspace ID without member email falls back to physical key and must ALSO fail closed!
	b1WsOnly, err := svc.QuotaHistory(ctx, QuotaHistoryRequest{
		Account: QuotaHistoryAccountTarget{
			AuthFileSnapshot:      "reused-phys.json",
			AuthIndex:             "idx-reused",
			AuthProviderSnapshot:  "codex",
			AuthAccountIDSnapshot: "ws-A",
		},
		Provider: "codex",
		Days:     7,
	})
	if err != nil {
		t.Fatalf("b1WsOnly: %v", err)
	}
	if len(b1WsOnly.Windows) != 0 || len(b1WsOnly.Cycles) != 0 {
		t.Fatalf("B1 workspace-only request without member leaked physical window: windows=%d", len(b1WsOnly.Windows))
	}

	// B5b + B6 + P2-3 on a clean Codex member credential with 2 cycles.
	cleanAcct := QuotaHistoryAccountTarget{
		AuthFileSnapshot:      "clean-r2.json",
		AuthIndex:             "idx-clean-r2",
		AuthProviderSnapshot:  "codex",
		AuthAccountIDSnapshot: "ws-clean",
		AccountSnapshot:       "clean@example.com",
	}
	cleanKey, _ := usageidentity.AccountKey(usageidentity.Fields{
		AuthFileSnapshot:      cleanAcct.AuthFileSnapshot,
		AuthIndex:             cleanAcct.AuthIndex,
		AuthProviderSnapshot:  "codex",
		AuthAccountIDSnapshot: cleanAcct.AuthAccountIDSnapshot,
		AccountSnapshot:       cleanAcct.AccountSnapshot,
	})
	c2Start := cSchedEnd
	c2End := now.Add(-2 * time.Hour).UnixMilli()
	if err := st.QuotaSnapshots.InsertObservationWrites(ctx, []model.AccountQuotaObservationWrite{
		// Cycle 1: legacy all scope on five-hour window
		mkObs("r2-c1-1", cleanKey, "five-hour", "all", "", cStart+10_000, cStart, cSchedEnd, 100.0),
		mkObs("r2-c1-2", cleanKey, "five-hour", "all", "", cStart+60_000, cStart, cSchedEnd, 99.0),
		// Cycle 2: newer cycle
		mkObs("r2-c2-1", cleanKey, "five-hour", "all", "", c2Start+10_000, c2Start, c2End, 100.0),
		mkObs("r2-c2-2", cleanKey, "five-hour", "all", "", c2Start+60_000, c2Start, c2End, 98.0),
	}); err != nil {
		t.Fatalf("insert clean cycles: %v", err)
	}
	// B5b: In cycle 2, insert 1 input-only request (priced!) + 1 output-only request (unpriced!) on partial-card.
	for _, ev := range []struct {
		hash    string
		ts      int64
		in, out int64
	}{
		{"r2-in-only", c2Start + 20_000, 10_000, 0},
		{"r2-out-only", c2Start + 30_000, 0, 10_000},
	} {
		if _, err := st.SQLDB().ExecContext(ctx, `insert into usage_events (
			event_hash, timestamp, timestamp_ms, provider, model, requested_model, resolved_model,
			auth_file_snapshot, auth_index, auth_provider_snapshot, auth_account_id_snapshot, account_snapshot,
			input_tokens, normalized_total_input_tokens, output_tokens, total_tokens, failed, created_at_ms
		) values (?, ?, ?, 'codex', 'partial-card', 'partial-card', 'partial-card', ?, ?, 'codex', ?, ?, ?, ?, ?, ?, 0, ?)`,
			ev.hash, time.UnixMilli(ev.ts).UTC().Format(time.RFC3339), ev.ts,
			cleanAcct.AuthFileSnapshot, cleanAcct.AuthIndex, cleanAcct.AuthAccountIDSnapshot, cleanAcct.AccountSnapshot,
			ev.in, ev.in, ev.out, ev.in+ev.out, ev.ts); err != nil {
			t.Fatalf("insert partial-card event: %v", err)
		}
	}

	// P2-3: Explicit card hint model_scope_key="codex_main" must match legacy stored `all` five-hour window!
	p1, err := svc.QuotaHistory(ctx, QuotaHistoryRequest{
		Account:          cleanAcct,
		Provider:         "codex",
		ProviderWindowID: "five-hour",
		ModelScopeKey:    "codex_main",
		Days:             7,
		Limit:            1,
	})
	if err != nil {
		t.Fatalf("P2-3/B5b/B6 page 1: %v", err)
	}
	if p1.SelectedWindowID == 0 || len(p1.Cycles) != 1 || !p1.HasMore || p1.NextCursor == "" {
		t.Fatalf("P2-3 legacy codex_main failed to match: win=%d cycles=%d hasMore=%v", p1.SelectedWindowID, len(p1.Cycles), p1.HasMore)
	}
	// B5b: List and Detail must BOTH report CostCoverage="partial", CostUSD=nil, AND exact PricedCalls=1!
	if p1.Cycles[0].Usage.CostCoverage != "partial" || p1.Cycles[0].Usage.CostUSD != nil || p1.Cycles[0].Usage.PricedCalls != 1 {
		t.Fatalf("B5b list cost coverage = (%q, %v, priced=%d), want (partial, nil, 1)", p1.Cycles[0].Usage.CostCoverage, p1.Cycles[0].Usage.CostUSD, p1.Cycles[0].Usage.PricedCalls)
	}
	if p1.Detail == nil || p1.Detail.Yield.CostCoverage != "partial" || p1.Detail.Yield.CostPerPP != nil || p1.Detail.CycleObserved.PricedCalls != 1 {
		t.Fatalf("B5b detail cost coverage = %+v, want partial/nil/priced=1", p1.Detail)
	}

	// B6: Move the UNSEEN older cycle's actual_start_ms & actual_end_ms OUT of the pinned [FromMS, ToMS) range
	// between page 1 and page 2! Because membership was snapshotted on page 1, page 2 must still return it cleanly!
	if _, err := st.SQLDB().ExecContext(ctx, `
		update account_quota_cycles
		set actual_start_ms = ?, actual_end_ms = ?, scheduled_end_ms = ?
		where id <> ? and activation_id = ?
	`, p1.FromMS-20*3600_000, p1.FromMS-15*3600_000, p1.FromMS-15*3600_000, p1.Cycles[0].CycleID, p1.Cycles[0].ActivationID); err != nil {
		t.Fatalf("mutate unseen cycle across boundary: %v", err)
	}
	p2, err := svc.QuotaHistory(ctx, QuotaHistoryRequest{
		Account:          cleanAcct,
		Provider:         "codex",
		ProviderWindowID: "five-hour",
		ModelScopeKey:    "codex_main",
		Days:             7,
		Limit:            1,
		Cursor:           p1.NextCursor,
	})
	if err != nil {
		t.Fatalf("B6 page 2: %v", err)
	}
	if len(p2.Cycles) != 1 || p2.Cycles[0].CycleID == p1.Cycles[0].CycleID {
		t.Fatalf("B6 unseen cycle disappeared or duplicated after crossing range boundary: p1=%d p2=%+v", p1.Cycles[0].CycleID, p2.Cycles)
	}
}

func TestServiceQuotaHistoryRound3Regressions(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "quota-history-r3.sqlite"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	svc := New(st)

	if err := st.SaveModelPrices(ctx, map[string]store.ModelPrice{
		"partial-card-r3": {
			Prompt:               2.0,
			PromptConfigured:     true,
			Completion:           0,
			CompletionConfigured: false,
		},
	}); err != nil {
		t.Fatalf("SaveModelPrices: %v", err)
	}

	nowMS := time.Now().UnixMilli()
	durSec := int64(5 * 3600)

	mkObs := func(id, key, provider, winID, scopeKind, scopeKey string, obsMS, startMS, endMS int64, rem float64) model.AccountQuotaObservationWrite {
		u := 100.0 - rem
		return model.AccountQuotaObservationWrite{
			Observation: model.AccountQuotaObservation{
				ObservationHash:   id,
				AccountKey:        key,
				Provider:          provider,
				Source:            "response_header",
				InventoryScopeKey: provider + ":main",
				InventoryMode:     "partial",
				ObservedAtMS:      obsMS,
				WindowCount:       1,
				CreatedAtMS:       obsMS,
			},
			Snapshots: []model.AccountQuotaSnapshot{{
				AccountKey:       key,
				Provider:         provider,
				ProviderWindowID: winID,
				WindowLabel:      winID,
				WindowKind:       "five_hour",
				WindowMode:       "fixed",
				ModelScopeKind:   scopeKind,
				ModelScopeKey:    scopeKey,
				Source:           "response_header",
				ObservedAtMS:     obsMS,
				BoundaryAccuracy: "exact",
				CycleStartMS:     &startMS,
				CycleEndMS:       &endMS,
				DurationSeconds:  &durSec,
				RemainingPercent: new(rem),
				UsedPercent:      &u,
			}},
		}
	}

	// 1. B1: Source-backed legacy physical identity verification must detect reused file in `source`
	//    AND reject source-only targets when conflicting workspace/member evidence exists.
	srcFile := "codex-legacy-source.json"
	srcPhysTarget := QuotaHistoryAccountTarget{
		Source:               srcFile,
		AuthProviderSnapshot: "codex",
	}
	srcPhysKey, ok := accountWindowUsageTargetKey(AccountWindowUsageTarget{
		Source:               srcPhysTarget.Source,
		AuthProviderSnapshot: srcPhysTarget.AuthProviderSnapshot,
	})
	if !ok {
		t.Fatalf("expected valid source-backed physical key")
	}
	cStart := nowMS - 4*3600_000
	cEnd := cStart + durSec*1000
	if err := st.QuotaSnapshots.InsertObservationWrites(ctx, []model.AccountQuotaObservationWrite{
		mkObs("r3-src-1", srcPhysKey, "codex", "five-hour", "all", "", cStart+10_000, cStart, cEnd, 100.0),
		mkObs("r3-src-2", srcPhysKey, "codex", "five-hour", "all", "", cStart+60_000, cStart, cEnd, 95.0),
	}); err != nil {
		t.Fatalf("insert source-backed physical window: %v", err)
	}
	// Two distinct accounts wrote events using legacy `source` (empty auth_file_snapshot).
	for _, row := range []struct {
		hash, ws, email string
		ts              int64
	}{
		{"r3-src-ev1", "ws-src-a", "a@example.com", cStart + 20_000},
		{"r3-src-ev2", "ws-src-b", "b@example.com", cStart + 30_000},
	} {
		if _, err := st.SQLDB().ExecContext(ctx, `insert into usage_events (
			event_hash, timestamp, timestamp_ms, provider, model, requested_model, resolved_model,
			source, auth_file_snapshot, auth_provider_snapshot, auth_account_id_snapshot, account_snapshot,
			input_tokens, normalized_total_input_tokens, output_tokens, total_tokens, failed, created_at_ms
		) values (?, ?, ?, 'codex', 'gpt-5.4', 'gpt-5.4', 'gpt-5.4', ?, '', 'codex', ?, ?, 1000, 1000, 500, 1500, 0, ?)`,
			row.hash, time.UnixMilli(row.ts).UTC().Format(time.RFC3339), row.ts,
			srcFile, row.ws, row.email, row.ts); err != nil {
			t.Fatalf("insert source-backed collision event: %v", err)
		}
	}
	// Both a source-only target AND an explicit-file target for the same filename must fail closed!
	for _, tc := range []struct {
		name   string
		target QuotaHistoryAccountTarget
	}{
		{"source-only", srcPhysTarget},
		{"explicit-file", QuotaHistoryAccountTarget{AuthFileSnapshot: srcFile, AuthProviderSnapshot: "codex"}},
	} {
		res, err := svc.QuotaHistory(ctx, QuotaHistoryRequest{Account: tc.target, Provider: "codex", Days: 7})
		if err != nil {
			t.Fatalf("B1 %s unexpected err: %v", tc.name, err)
		}
		if len(res.Windows) != 0 || len(res.Cycles) != 0 {
			t.Fatalf("B1 %s reused source-backed file must fail closed, got windows=%d cycles=%d", tc.name, len(res.Windows), len(res.Cycles))
		}
	}

	// 1b. Padded legacy source values must remain matched by the trimmed UNION branch and fail closed.
	paddedFile := "codex-padded-source.json"
	paddedPhysTarget := QuotaHistoryAccountTarget{
		AuthFileSnapshot:     paddedFile,
		AuthProviderSnapshot: "codex",
	}
	paddedPhysKey, ok := accountWindowUsageTargetKey(AccountWindowUsageTarget{
		AuthFileSnapshot:     paddedPhysTarget.AuthFileSnapshot,
		AuthProviderSnapshot: paddedPhysTarget.AuthProviderSnapshot,
	})
	if !ok {
		t.Fatalf("expected valid padded physical key")
	}
	if err := st.QuotaSnapshots.InsertObservationWrites(ctx, []model.AccountQuotaObservationWrite{
		mkObs("r3-pad-1", paddedPhysKey, "codex", "five-hour", "all", "", cStart+10_000, cStart, cEnd, 100.0),
		mkObs("r3-pad-2", paddedPhysKey, "codex", "five-hour", "all", "", cStart+60_000, cStart, cEnd, 90.0),
	}); err != nil {
		t.Fatalf("insert padded physical window: %v", err)
	}
	for _, row := range []struct {
		hash, ws, email string
		ts              int64
	}{
		{"r3-pad-ev1", "ws-pad-a", "pa@example.com", cStart + 20_000},
		{"r3-pad-ev2", "ws-pad-b", "pb@example.com", cStart + 30_000},
	} {
		if _, err := st.SQLDB().ExecContext(ctx, `insert into usage_events (
			event_hash, timestamp, timestamp_ms, provider, model, requested_model, resolved_model,
			source, auth_file_snapshot, auth_provider_snapshot, auth_account_id_snapshot, account_snapshot,
			input_tokens, normalized_total_input_tokens, output_tokens, total_tokens, failed, created_at_ms
		) values (?, ?, ?, 'codex', 'gpt-5.4', 'gpt-5.4', 'gpt-5.4', ?, '', 'codex', ?, ?, 1000, 1000, 500, 1500, 0, ?)`,
			row.hash, time.UnixMilli(row.ts).UTC().Format(time.RFC3339), row.ts,
			"  "+paddedFile+"  ", row.ws, row.email, row.ts); err != nil {
			t.Fatalf("insert padded collision event: %v", err)
		}
	}
	if res, err := svc.QuotaHistory(ctx, QuotaHistoryRequest{Account: paddedPhysTarget, Provider: "codex", Days: 7}); err != nil {
		t.Fatalf("padded source unexpected err: %v", err)
	} else if len(res.Windows) != 0 || len(res.Cycles) != 0 {
		t.Fatalf("padded reused source must fail closed, got windows=%d cycles=%d", len(res.Windows), len(res.Cycles))
	}

	// 1c. Canceled context during physical identity verification must propagate error instead of 200 empty.
	canceledCtx, cancelFn := context.WithCancel(ctx)
	cancelFn()
	if _, err := svc.QuotaHistory(canceledCtx, QuotaHistoryRequest{Account: paddedPhysTarget, Provider: "codex", Days: 7}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled physical-key query err = %v, want context.Canceled", err)
	}

	// 2. B2: Disjoint eras separated by a short excluded interval (5m < gapThresholdMS) must NOT
	//    bridge a valid yield drop OR compute list observed_drop_pp across the excluded gap.
	e1Start := cStart
	e1End := cStart + 10*60_000
	e2Start := cStart + 15*60_000 // 5-minute excluded gap [10m, 15m]
	e2End := cStart + 30*60_000
	capEnd := cEnd
	disjointRanges, denyAll := quotasnapshotrepo.ResolveObservedRangesForCycle([]quotasnapshotrepo.HistoryAccountScope{
		{AccountKey: "era-key", ValidFromMS: &e1Start, ValidUntilMS: &e1End},
		{AccountKey: "era-key", ValidFromMS: &e2Start, ValidUntilMS: &e2End},
	}, "era-key", cStart, &capEnd, false)
	if denyAll || len(disjointRanges) != 2 {
		t.Fatalf("B2 expected 2 disjoint eras, got deny=%v ranges=%+v", denyAll, disjointRanges)
	}
	b2Snaps := []QuotaYieldSnapshotInput{
		{ID: 1, ObservedAtMS: cStart + 5*60_000, Source: "response_header", RemainingPercent: new(90.0), EraIndex: quotasnapshotrepo.ObservedEraIndexForTimestamp(cStart+5*60_000, disjointRanges)},
		{ID: 2, ObservedAtMS: cStart + 18*60_000, Source: "response_header", RemainingPercent: new(80.0), EraIndex: quotasnapshotrepo.ObservedEraIndexForTimestamp(cStart+18*60_000, disjointRanges)},
	}
	b2Res := ComputeQuotaCycleYield(cStart, cEnd, "closed", "exact", &durSec, b2Snaps, []QuotaYieldEventInput{
		{EventID: 1, TimestampMS: cStart + 16*60_000, TotalTokens: 50_000, Priced: true, CostUSD: 0.5},
	})
	if b2Res.Yield.ValidDropPP != 0 || b2Res.Yield.Eligible {
		t.Fatalf("B2 disjoint eras must not form a valid drop across excluded gap: %+v", b2Res.Yield)
	}
	if len(b2Res.Segments) != 1 || b2Res.Segments[0].Kind != "break" || b2Res.Segments[0].BreakReason != "lineage_gap" {
		t.Fatalf("B2 expected lineage_gap break segment, got %+v", b2Res.Segments)
	}
	// Verify list summary also marks SpansDisjointEras=true -> ObservedDropPP=nil on disjoint-era cycle.
	if err := st.QuotaSnapshots.InsertObservationWrites(ctx, []model.AccountQuotaObservationWrite{
		mkObs("r3-era-1", "era-key", "antigravity", "main", "all", "", cStart+5*60_000, cStart, cEnd, 90.0),
		mkObs("r3-era-2", "era-key", "antigravity", "main", "all", "", cStart+18*60_000, cStart, cEnd, 80.0),
	}); err != nil {
		t.Fatalf("insert era-key cycle: %v", err)
	}
	eraPage, err := st.QuotaSnapshots.ListHistoryCycles(ctx, quotasnapshotrepo.HistoryCyclesQuery{
		AccountScopes: []quotasnapshotrepo.HistoryAccountScope{
			{AccountKey: "era-key", ValidFromMS: &e1Start, ValidUntilMS: &e1End},
			{AccountKey: "era-key", ValidFromMS: &e2Start, ValidUntilMS: &e2End},
		},
		Provider: "antigravity",
		NowMS:    nowMS,
		Limit:    10,
	})
	if err != nil || len(eraPage.Cycles) != 1 || !eraPage.Cycles[0].SpansDisjointEras {
		t.Fatalf("B2 list summary must mark SpansDisjointEras=true: err=%v cycles=%+v", err, eraPage.Cycles)
	}

	// 3. B3: Forward actual_start_ms correction must exclude pre-start snapshots in BOTH list and detail!
	fwdAcct := QuotaHistoryAccountTarget{
		AuthFileSnapshot:     "ag-fwd.json",
		AuthIndex:            "idx-fwd",
		AuthProviderSnapshot: "antigravity",
		AccountSnapshot:      "fwd@example.com",
	}
	fwdKey, _ := accountWindowUsageTargetKey(AccountWindowUsageTarget{
		AuthFileSnapshot:     fwdAcct.AuthFileSnapshot,
		AuthIndex:            fwdAcct.AuthIndex,
		AuthProviderSnapshot: fwdAcct.AuthProviderSnapshot,
		AccountSnapshot:      fwdAcct.AccountSnapshot,
	})
	fwdStart := nowMS - 3*3600_000
	fwdEnd := fwdStart + durSec*1000
	if err := st.QuotaSnapshots.InsertObservationWrites(ctx, []model.AccountQuotaObservationWrite{
		mkObs("r3-fwd-pre", fwdKey, "antigravity", "main", "all", "", fwdStart+10_000, fwdStart, fwdEnd, 100.0),
		mkObs("r3-fwd-in1", fwdKey, "antigravity", "main", "all", "", fwdStart+600_000, fwdStart, fwdEnd, 90.0),
		mkObs("r3-fwd-in2", fwdKey, "antigravity", "main", "all", "", fwdStart+900_000, fwdStart, fwdEnd, 88.0),
	}); err != nil {
		t.Fatalf("insert fwd cycle: %v", err)
	}
	// Simulate lifecycle moving active cycle's actual_start_ms forward past the first snapshot (fwdStart+10_000).
	movedStart := fwdStart + 300_000
	if _, err := st.SQLDB().ExecContext(ctx, `
		update account_quota_cycles set actual_start_ms = ?
		where activation_id in (
			select a.id from account_quota_window_activations a
			join account_quota_windows w on w.id = a.window_id
			where w.account_key = ?
		)
	`, movedStart, fwdKey); err != nil {
		t.Fatalf("move actual_start_ms forward: %v", err)
	}
	if _, err := st.SQLDB().ExecContext(ctx, `insert into usage_events (
		event_hash, timestamp, timestamp_ms, provider, model, requested_model, resolved_model,
		auth_file_snapshot, auth_index, auth_provider_snapshot, account_snapshot,
		input_tokens, normalized_total_input_tokens, output_tokens, total_tokens, failed, created_at_ms
	) values ('r3-fwd-ev', ?, ?, 'antigravity', 'claude-sonnet-4-5', 'claude-sonnet-4-5', 'claude-sonnet-4-5', ?, ?, 'antigravity', ?, 1000, 1000, 500, 1500, 0, ?)`,
		time.UnixMilli(fwdStart+750_000).UTC().Format(time.RFC3339), fwdStart+750_000,
		fwdAcct.AuthFileSnapshot, fwdAcct.AuthIndex, fwdAcct.AccountSnapshot, fwdStart+750_000); err != nil {
		t.Fatalf("insert fwd event: %v", err)
	}
	fwdResp, err := svc.QuotaHistory(ctx, QuotaHistoryRequest{Account: fwdAcct, Provider: "antigravity", Days: 7})
	if err != nil || len(fwdResp.Cycles) != 1 || fwdResp.Detail == nil {
		t.Fatalf("B3 forward start history failed: err=%v cycles=%d", err, len(fwdResp.Cycles))
	}
	if fwdResp.Cycles[0].SnapshotCount != 2 || fwdResp.Cycles[0].ObservedDropPP == nil || math.Abs(*fwdResp.Cycles[0].ObservedDropPP-2.0) > 1e-6 {
		t.Fatalf("B3 pre-start snapshot leaked into list summary: count=%d drop=%v", fwdResp.Cycles[0].SnapshotCount, fwdResp.Cycles[0].ObservedDropPP)
	}
	if fwdResp.Detail.SnapshotCount != 2 || math.Abs(fwdResp.Detail.Yield.ValidDropPP-2.0) > 1e-6 {
		t.Fatalf("B3 pre-start snapshot leaked into detail yield: count=%d drop=%.4f", fwdResp.Detail.SnapshotCount, fwdResp.Detail.Yield.ValidDropPP)
	}

	// 4. B5 (single-call mixed component) + Codex Main attribution (legacy `primary`/`all` excludes Spark) + Detail selector drift
	mainAcct := QuotaHistoryAccountTarget{
		AuthFileSnapshot:      "codex-main-r3.json",
		AuthIndex:             "idx-main-r3",
		AuthProviderSnapshot:  "codex",
		AuthAccountIDSnapshot: "ws-main-r3",
		AccountSnapshot:       "main-r3@example.com",
	}
	mainKey, _ := accountWindowUsageTargetKey(AccountWindowUsageTarget{
		AuthFileSnapshot:      mainAcct.AuthFileSnapshot,
		AuthIndex:             mainAcct.AuthIndex,
		AuthProviderSnapshot:  mainAcct.AuthProviderSnapshot,
		AuthAccountIDSnapshot: mainAcct.AuthAccountIDSnapshot,
		AccountSnapshot:       mainAcct.AccountSnapshot,
	})
	mStart := nowMS - 2*3600_000
	mEnd := mStart + durSec*1000
	// Legacy Codex Main stored as provider_window_id="primary" with model_scope_kind="all", plus a second Spark window!
	if err := st.QuotaSnapshots.InsertObservationWrites(ctx, []model.AccountQuotaObservationWrite{
		mkObs("r3-main-1", mainKey, "codex", "primary", "all", "", mStart+10_000, mStart, mEnd, 100.0),
		mkObs("r3-main-2", mainKey, "codex", "primary", "all", "", mStart+120_000, mStart, mEnd, 96.0),
		mkObs("r3-spark-1", mainKey, "codex", "spark-five-hour", "models", "", mStart+10_000, mStart, mEnd, 100.0),
	}); err != nil {
		t.Fatalf("insert codex main+spark windows: %v", err)
	}
	// Single mixed-component request on partial-card-r3 (both covered input + uncovered output -> 0 priced calls, unavailable!)
	// PLUS a Spark request (gpt-5.3-codex-spark) that MUST be excluded from Codex Main attribution!
	for _, ev := range []struct {
		hash, model string
		ts, in, out int64
	}{
		{"r3-main-mixed", "partial-card-r3", mStart + 30_000, 10_000, 5_000},
		{"r3-spark-req", "gpt-5.3-codex-spark", mStart + 40_000, 20_000, 10_000},
	} {
		if _, err := st.SQLDB().ExecContext(ctx, `insert into usage_events (
			event_hash, timestamp, timestamp_ms, provider, model, requested_model, resolved_model,
			auth_file_snapshot, auth_index, auth_provider_snapshot, auth_account_id_snapshot, account_snapshot,
			input_tokens, normalized_total_input_tokens, output_tokens, total_tokens, failed, created_at_ms
		) values (?, ?, ?, 'codex', ?, ?, ?, ?, ?, 'codex', ?, ?, ?, ?, ?, ?, 0, ?)`,
			ev.hash, time.UnixMilli(ev.ts).UTC().Format(time.RFC3339), ev.ts,
			ev.model, ev.model, ev.model,
			mainAcct.AuthFileSnapshot, mainAcct.AuthIndex, mainAcct.AuthAccountIDSnapshot, mainAcct.AccountSnapshot,
			ev.in, ev.in, ev.out, ev.in+ev.out, ev.ts); err != nil {
			t.Fatalf("insert main/spark event: %v", err)
		}
	}
	// Query using canonical `five-hour` + `codex_main` (P2-3 legacy `primary` alias match!)
	mainResp, err := svc.QuotaHistory(ctx, QuotaHistoryRequest{
		Account:          mainAcct,
		Provider:         "codex",
		ProviderWindowID: "five-hour",
		ModelScopeKey:    "codex_main",
		Days:             7,
	})
	if err != nil || mainResp.SelectedWindowID == 0 || len(mainResp.Cycles) != 1 || mainResp.Detail == nil {
		t.Fatalf("P2-3/Main query failed: err=%v win=%d cycles=%d", err, mainResp.SelectedWindowID, len(mainResp.Cycles))
	}
	// Spark request MUST be excluded from BOTH list and detail (only 1 request, 15,000 tokens)!
	if mainResp.Cycles[0].Usage.Requests != 1 || mainResp.Cycles[0].Usage.TotalTokens != 15_000 {
		t.Fatalf("Codex Main list admitted Spark traffic: %+v", mainResp.Cycles[0].Usage)
	}
	if mainResp.Detail.CycleObserved.Requests != 1 || mainResp.Detail.CycleObserved.TotalTokens != 15_000 {
		t.Fatalf("Codex Main detail admitted Spark traffic: %+v", mainResp.Detail.CycleObserved)
	}
	// B5 single-call mixed component parity: BOTH list and detail must report PricedCalls=0 and CostCoverage="unavailable"!
	if mainResp.Cycles[0].Usage.PricedCalls != 0 || mainResp.Cycles[0].Usage.CostCoverage != "unavailable" {
		t.Fatalf("B5 list single mixed-component call = (%d, %q), want (0, unavailable)", mainResp.Cycles[0].Usage.PricedCalls, mainResp.Cycles[0].Usage.CostCoverage)
	}
	if mainResp.Detail.CycleObserved.PricedCalls != 0 || mainResp.Detail.Yield.CostCoverage != "unavailable" {
		t.Fatalf("B5 detail single mixed-component call = (%d, %q), want (0, unavailable)", mainResp.Detail.CycleObserved.PricedCalls, mainResp.Detail.Yield.CostCoverage)
	}
	// Detail selector drift: requesting Spark's cycle_id while viewing the Main window must NOT pair cross-window detail!
	var sparkCycleID int64
	if err := st.SQLDB().QueryRowContext(ctx, `
		select c.id from account_quota_cycles c
		join account_quota_window_activations a on a.id = c.activation_id
		join account_quota_windows w on w.id = a.window_id
		where w.account_key = ? and w.provider_window_id = 'spark-five-hour'
		limit 1
	`, mainKey).Scan(&sparkCycleID); err != nil || sparkCycleID <= 0 {
		t.Fatalf("find spark cycle id: err=%v id=%d", err, sparkCycleID)
	}
	driftResp, err := svc.QuotaHistory(ctx, QuotaHistoryRequest{
		Account:          mainAcct,
		Provider:         "codex",
		ProviderWindowID: "five-hour",
		ModelScopeKey:    "codex_main",
		DetailCycleID:    sparkCycleID,
		Days:             7,
	})
	if err != nil {
		t.Fatalf("detail selector drift query failed: %v", err)
	}
	if driftResp.Detail != nil {
		t.Fatalf("detail selector drift paired cycle from another window: %+v", driftResp.Detail)
	}

	// 5. B6: Full 90-day pagination past 360 cycles (440 cycles > 432 five-hour cycles in 90 days)
	//    must return EVERY unique cycle ID with zero drops and zero duplicates.
	pagAcct := QuotaHistoryAccountTarget{
		AuthFileSnapshot:     "ag-pag440.json",
		AuthIndex:            "idx-pag440",
		AuthProviderSnapshot: "antigravity",
		AccountSnapshot:      "pag440@example.com",
	}
	pagKey, _ := accountWindowUsageTargetKey(AccountWindowUsageTarget{
		AuthFileSnapshot:     pagAcct.AuthFileSnapshot,
		AuthIndex:            pagAcct.AuthIndex,
		AuthProviderSnapshot: pagAcct.AuthProviderSnapshot,
		AccountSnapshot:      pagAcct.AccountSnapshot,
	})
	const totalCycles = 440
	baseCycleStart := nowMS - 88*24*3600_000
	stepMS := int64(4 * 3600_000) // 4h spacing -> 440 cycles fit inside ~73 days (< 90 days)
	if err := st.QuotaSnapshots.InsertObservationWrites(ctx, []model.AccountQuotaObservationWrite{
		mkObs("r3-pag440-seed", pagKey, "antigravity", "five-hour", "all", "", baseCycleStart+10_000, baseCycleStart, baseCycleStart+stepMS, 100.0),
	}); err != nil {
		t.Fatalf("seed pag440 window: %v", err)
	}
	var actID int64
	if err := st.SQLDB().QueryRowContext(ctx, `
		select a.id from account_quota_window_activations a
		join account_quota_windows w on w.id = a.window_id
		where w.account_key = ?
		limit 1
	`, pagKey).Scan(&actID); err != nil || actID <= 0 {
		t.Fatalf("find pag440 activation: err=%v actID=%d", err, actID)
	}
	tx, err := st.SQLDB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin pag440 tx: %v", err)
	}
	for i := 1; i < totalCycles; i++ {
		cs := baseCycleStart + int64(i)*stepMS
		ce := cs + stepMS
		if _, err := tx.ExecContext(ctx, `insert into account_quota_cycles (
			activation_id, provider_cycle_key, state, scheduled_start_ms, scheduled_end_ms,
			actual_start_ms, actual_end_ms, duration_seconds, end_reason, boundary_accuracy,
			created_at_ms, updated_at_ms
		) values (?, ?, 'closed', ?, ?, ?, ?, ?, 'scheduled', 'exact', ?, ?)`,
			actID, fmt.Sprintf("pag440-%d", i), cs, ce, cs, ce, stepMS/1000, cs, ce); err != nil {
			_ = tx.Rollback()
			t.Fatalf("insert pag440 cycle %d: %v", i, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit pag440 cycles: %v", err)
	}

	seenIDs := make(map[int64]struct{}, totalCycles)
	cursor := ""
	pages := 0
	for {
		pages++
		if pages > 25 {
			t.Fatalf("B6 pagination loop exceeded expected page count")
		}
		p, err := svc.QuotaHistory(ctx, QuotaHistoryRequest{
			Account:  pagAcct,
			Provider: "antigravity",
			Days:     90,
			Limit:    30,
			Cursor:   cursor,
		})
		if err != nil {
			t.Fatalf("B6 page %d failed: %v", pages, err)
		}
		for _, item := range p.Cycles {
			if _, dup := seenIDs[item.CycleID]; dup {
				t.Fatalf("B6 duplicate cycle ID %d on page %d", item.CycleID, pages)
			}
			seenIDs[item.CycleID] = struct{}{}
		}
		if !p.HasMore {
			break
		}
		if p.NextCursor == "" {
			t.Fatalf("B6 HasMore=true on page %d but NextCursor is empty", pages)
		}
		cursor = p.NextCursor
	}
	if len(seenIDs) != totalCycles {
		t.Fatalf("B6 collected %d unique cycles across %d pages, want %d", len(seenIDs), pages, totalCycles)
	}
}

func TestServiceQuotaHistoryRound4Regressions(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "quota-history-r4.sqlite"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	svc := New(st)

	nowMS := time.Now().UnixMilli()
	durSec := int64(5 * 3600)

	mkObs := func(id, key, provider, winID, scopeKind, scopeKey string, obsMS, startMS, endMS int64, rem float64) model.AccountQuotaObservationWrite {
		u := 100.0 - rem
		return model.AccountQuotaObservationWrite{
			Observation: model.AccountQuotaObservation{
				ObservationHash:   id,
				AccountKey:        key,
				Provider:          provider,
				Source:            "response_header",
				InventoryScopeKey: provider + ":main",
				InventoryMode:     "partial",
				ObservedAtMS:      obsMS,
				WindowCount:       1,
				CreatedAtMS:       obsMS,
			},
			Snapshots: []model.AccountQuotaSnapshot{{
				AccountKey:       key,
				Provider:         provider,
				ProviderWindowID: winID,
				WindowLabel:      winID,
				WindowKind:       "five_hour",
				WindowMode:       "fixed",
				ModelScopeKind:   scopeKind,
				ModelScopeKey:    scopeKey,
				Source:           "response_header",
				ObservedAtMS:     obsMS,
				BoundaryAccuracy: "exact",
				CycleStartMS:     &startMS,
				CycleEndMS:       &endMS,
				DurationSeconds:  &durSec,
				RemainingPercent: new(rem),
				UsedPercent:      &u,
			}},
		}
	}

	// 1. B1: Reused physical credential MUST stay rejected BEFORE and AFTER raw usage_events deletion
	//    (using retained usage_codex_legacy_identity_evidence_v1 + archive deletion fail-closed guard).
	reusedTarget := QuotaHistoryAccountTarget{
		AuthFileSnapshot:     "codex-reused-del.json",
		AuthIndex:            "idx-reused-del",
		AuthProviderSnapshot: "codex",
	}
	reusedKey, _ := accountWindowUsageTargetKey(AccountWindowUsageTarget{
		AuthFileSnapshot:     reusedTarget.AuthFileSnapshot,
		AuthIndex:            reusedTarget.AuthIndex,
		AuthProviderSnapshot: reusedTarget.AuthProviderSnapshot,
	})
	cStart := nowMS - 4*3600_000
	cEnd := cStart + durSec*1000
	if err := st.QuotaSnapshots.InsertObservationWrites(ctx, []model.AccountQuotaObservationWrite{
		mkObs("r4-b1-1", reusedKey, "codex", "five-hour", "all", "", cStart+10_000, cStart, cEnd, 100.0),
		mkObs("r4-b1-2", reusedKey, "codex", "five-hour", "all", "", cStart+60_000, cStart, cEnd, 95.0),
	}); err != nil {
		t.Fatalf("insert reused physical window: %v", err)
	}
	for _, row := range []struct {
		hash, ws, email string
		ts              int64
	}{
		{"r4-b1-ev1", "ws-del-a", "a@example.com", cStart + 20_000},
		{"r4-b1-ev2", "ws-del-b", "b@example.com", cStart + 30_000},
	} {
		if _, err := st.SQLDB().ExecContext(ctx, `insert into usage_events (
			event_hash, timestamp, timestamp_ms, provider, model, requested_model, resolved_model,
			auth_file_snapshot, auth_index, auth_provider_snapshot, auth_account_id_snapshot, account_snapshot,
			input_tokens, normalized_total_input_tokens, output_tokens, total_tokens, failed, created_at_ms
		) values (?, ?, ?, 'codex', 'gpt-5.4', 'gpt-5.4', 'gpt-5.4', ?, ?, 'codex', ?, ?, 1000, 1000, 500, 1500, 0, ?)`,
			row.hash, time.UnixMilli(row.ts).UTC().Format(time.RFC3339), row.ts,
			reusedTarget.AuthFileSnapshot, reusedTarget.AuthIndex, row.ws, row.email, row.ts); err != nil {
			t.Fatalf("insert reused collision event: %v", err)
		}
	}
	if _, err := st.CatchUpCodexLegacyIdentityEvidence(ctx, 1000, nowMS); err != nil {
		t.Fatalf("CatchUpCodexLegacyIdentityEvidence: %v", err)
	}
	beforeDel, err := svc.QuotaHistory(ctx, QuotaHistoryRequest{Account: reusedTarget, Provider: "codex", Days: 7})
	if err != nil {
		t.Fatalf("B1 before raw delete: %v", err)
	}
	if len(beforeDel.Windows) != 0 || len(beforeDel.Cycles) != 0 {
		t.Fatalf("B1 before raw delete must fail closed, got windows=%d cycles=%d", len(beforeDel.Windows), len(beforeDel.Cycles))
	}
	// Delete all raw usage_events (simulating archive retention deletion).
	if _, err := st.SQLDB().ExecContext(ctx, `delete from usage_events`); err != nil {
		t.Fatalf("delete usage_events: %v", err)
	}
	afterDel, err := svc.QuotaHistory(ctx, QuotaHistoryRequest{Account: reusedTarget, Provider: "codex", Days: 7})
	if err != nil {
		t.Fatalf("B1 after raw delete: %v", err)
	}
	if len(afterDel.Windows) != 0 || len(afterDel.Cycles) != 0 {
		t.Fatalf("B1 after raw delete must STILL fail closed via retained evidence, got windows=%d cycles=%d", len(afterDel.Windows), len(afterDel.Cycles))
	}

	// 2. B5: Full requested-model rate card (`example(high)`) with empty resolved_model MUST match
	//    in BOTH list and detail on BOTH raw reads AND projected reads!
	if err := st.SaveModelPrices(ctx, map[string]store.ModelPrice{
		"example(high)": {
			Prompt:               4.0,
			PromptConfigured:     true,
			Completion:           12.0,
			CompletionConfigured: true,
		},
	}); err != nil {
		t.Fatalf("SaveModelPrices example(high): %v", err)
	}
	aliasAcct := QuotaHistoryAccountTarget{
		AuthFileSnapshot:      "codex-alias-r4.json",
		AuthIndex:             "idx-alias-r4",
		AuthProviderSnapshot:  "codex",
		AuthAccountIDSnapshot: "ws-alias-r4",
		AccountSnapshot:       "alias-r4@example.com",
	}
	aliasKey, _ := accountWindowUsageTargetKey(AccountWindowUsageTarget{
		AuthFileSnapshot:      aliasAcct.AuthFileSnapshot,
		AuthIndex:             aliasAcct.AuthIndex,
		AuthProviderSnapshot:  aliasAcct.AuthProviderSnapshot,
		AuthAccountIDSnapshot: aliasAcct.AuthAccountIDSnapshot,
		AccountSnapshot:       aliasAcct.AccountSnapshot,
	})
	aStart := nowMS - 3*3600_000
	aEnd := aStart + durSec*1000
	if err := st.QuotaSnapshots.InsertObservationWrites(ctx, []model.AccountQuotaObservationWrite{
		mkObs("r4-b5-1", aliasKey, "codex", "primary", "all", "", aStart+10_000, aStart, aEnd, 100.0),
		mkObs("r4-b5-2", aliasKey, "codex", "primary", "all", "", aStart+120_000, aStart, aEnd, 96.0),
	}); err != nil {
		t.Fatalf("insert alias window: %v", err)
	}
	evTS := aStart + 30_000
	if _, err := st.SQLDB().ExecContext(ctx, `insert into usage_events (
		event_hash, timestamp, timestamp_ms, provider, model, requested_model, resolved_model,
		auth_file_snapshot, auth_index, auth_provider_snapshot, auth_account_id_snapshot, account_snapshot,
		input_tokens, normalized_total_input_tokens, output_tokens, total_tokens, failed, created_at_ms
	) values ('r4-b5-ev', ?, ?, 'codex', 'example(high)', 'example(high)', '', ?, ?, 'codex', ?, ?, 500000, 500000, 250000, 750000, 0, ?)`,
		time.UnixMilli(evTS).UTC().Format(time.RFC3339), evTS,
		aliasAcct.AuthFileSnapshot, aliasAcct.AuthIndex, aliasAcct.AuthAccountIDSnapshot, aliasAcct.AccountSnapshot, evTS); err != nil {
		t.Fatalf("insert example(high) event: %v", err)
	}
	// Expected cost: 0.5M * $4 + 0.25M * $12 = $2 + $3 = $5.00
	checkAliasParity := func(phase string) {
		t.Helper()
		res, err := svc.QuotaHistory(ctx, QuotaHistoryRequest{
			Account:          aliasAcct,
			Provider:         "codex",
			ProviderWindowID: "five-hour",
			ModelScopeKey:    "codex_main",
			Days:             7,
		})
		if err != nil || len(res.Cycles) != 1 || res.Detail == nil {
			t.Fatalf("B5 %s query failed: err=%v cycles=%d detail=%v", phase, err, len(res.Cycles), res.Detail)
		}
		item := res.Cycles[0]
		// P2-2: Legacy Codex `primary`/`all` cycle item must expose effective `family/codex_main` scope.
		if item.ModelScopeKind != "family" || item.ModelScopeKey != "codex_main" {
			t.Fatalf("P2-2 %s legacy Main cycle scope = (%q, %q), want (family, codex_main)", phase, item.ModelScopeKind, item.ModelScopeKey)
		}
		if item.Usage.PricedCalls != 1 || item.Usage.CostCoverage != "complete" || item.Usage.CostUSD == nil || math.Abs(*item.Usage.CostUSD-5.0) > 1e-6 {
			t.Fatalf("B5 %s list pricing mismatch: %+v", phase, item.Usage)
		}
		if res.Detail.CycleObserved.PricedCalls != 1 || res.Detail.Yield.CostCoverage != "complete" || res.Detail.CycleObserved.CostUSD == nil || math.Abs(*res.Detail.CycleObserved.CostUSD-5.0) > 1e-6 {
			t.Fatalf("B5 %s detail pricing mismatch: observed=%+v yield=%+v", phase, res.Detail.CycleObserved, res.Detail.Yield)
		}
		// Invalid explicit ActivationID must NOT silently widen to all generations!
		badAct, err := svc.QuotaHistory(ctx, QuotaHistoryRequest{
			Account:          aliasAcct,
			Provider:         "codex",
			ProviderWindowID: "five-hour",
			ModelScopeKey:    "codex_main",
			ActivationID:     999999,
			DetailCycleID:    item.CycleID,
			Days:             7,
		})
		if err != nil {
			t.Fatalf("invalid activation query err: %v", err)
		}
		if badAct.SelectedWindowID != 0 || len(badAct.Cycles) != 0 || badAct.Detail != nil {
			t.Fatalf("invalid explicit activation widened request: win=%d cycles=%d detail=%v", badAct.SelectedWindowID, len(badAct.Cycles), badAct.Detail)
		}
	}
	// Check on RAW reads first (before projection catch-up).
	checkAliasParity("raw")
	// Populate monitoring projection + stats and verify exact same parity on PROJECTED reads.
	if _, err := st.CatchUpUsageMonitoringProjection(ctx, 1000, nowMS); err != nil {
		t.Fatalf("CatchUpUsageMonitoringProjection: %v", err)
	}
	if _, err := st.CatchUpUsageMonitoringStats(ctx, 1000, nowMS); err != nil {
		t.Fatalf("CatchUpUsageMonitoringStats: %v", err)
	}
	checkAliasParity("projected")

	// 3. B6: >4,000 cycles (4,100 thirty-minute cycles inside 86 days) with live actual_start_ms
	//    boundary mutations around cycle #4,000 between page 1 and later pages MUST preserve
	//    100% immutable membership with zero skips, zero duplicates, and CyclesTruncated=false!
	pagAcct := QuotaHistoryAccountTarget{
		AuthFileSnapshot:     "ag-pag4100.json",
		AuthIndex:            "idx-pag4100",
		AuthProviderSnapshot: "antigravity",
		AccountSnapshot:      "pag4100@example.com",
	}
	pagKey, _ := accountWindowUsageTargetKey(AccountWindowUsageTarget{
		AuthFileSnapshot:     pagAcct.AuthFileSnapshot,
		AuthIndex:            pagAcct.AuthIndex,
		AuthProviderSnapshot: pagAcct.AuthProviderSnapshot,
		AccountSnapshot:      pagAcct.AccountSnapshot,
	})
	const totalCycles = 4100
	stepMS := int64(30 * 60_000) // 30-minute fixed cycles -> 4,100 cycles = ~85.4 days (< 90 days)
	baseCycleStart := nowMS - int64(totalCycles+10)*stepMS
	if err := st.QuotaSnapshots.InsertObservationWrites(ctx, []model.AccountQuotaObservationWrite{
		mkObs("r4-pag4100-seed", pagKey, "antigravity", "half-hour", "all", "", baseCycleStart+5_000, baseCycleStart, baseCycleStart+stepMS, 100.0),
	}); err != nil {
		t.Fatalf("seed pag4100 window: %v", err)
	}
	var actID int64
	if err := st.SQLDB().QueryRowContext(ctx, `
		select a.id from account_quota_window_activations a
		join account_quota_windows w on w.id = a.window_id
		where w.account_key = ?
		limit 1
	`, pagKey).Scan(&actID); err != nil || actID <= 0 {
		t.Fatalf("find pag4100 activation: err=%v actID=%d", err, actID)
	}
	tx, err := st.SQLDB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin pag4100 tx: %v", err)
	}
	for i := 1; i < totalCycles; i++ {
		cs := baseCycleStart + int64(i)*stepMS
		ce := cs + stepMS
		if _, err := tx.ExecContext(ctx, `insert into account_quota_cycles (
			activation_id, provider_cycle_key, state, scheduled_start_ms, scheduled_end_ms,
			actual_start_ms, actual_end_ms, duration_seconds, end_reason, boundary_accuracy,
			created_at_ms, updated_at_ms
		) values (?, ?, 'closed', ?, ?, ?, ?, ?, 'scheduled', 'exact', ?, ?)`,
			actID, fmt.Sprintf("pag4100-%d", i), cs, ce, cs, ce, stepMS/1000, cs, ce); err != nil {
			_ = tx.Rollback()
			t.Fatalf("insert pag4100 cycle %d: %v", i, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit pag4100 cycles: %v", err)
	}

	p1, err := svc.QuotaHistory(ctx, QuotaHistoryRequest{
		Account:  pagAcct,
		Provider: "antigravity",
		Days:     90,
		Limit:    30,
	})
	if err != nil || len(p1.Cycles) != 30 || !p1.HasMore || p1.CyclesTruncated || p1.NextCursor == "" {
		t.Fatalf("B6 4100 page 1 failed: err=%v len=%d hasMore=%v trunc=%v", err, len(p1.Cycles), p1.HasMore, p1.CyclesTruncated)
	}
	// Mutate actual_start_ms across the old 4,000 boundary after page 1 is issued:
	// move a returned page-1 cycle EARLIER than cycle #4,000 AND move cycle #4,005 LATER than cycle #3,995!
	if _, err := st.SQLDB().ExecContext(ctx, `
		update account_quota_cycles set actual_start_ms = ? where id = ?
	`, baseCycleStart+50*stepMS, p1.Cycles[0].CycleID); err != nil {
		t.Fatalf("mutate returned cycle start earlier: %v", err)
	}
	if _, err := st.SQLDB().ExecContext(ctx, `
		update account_quota_cycles set actual_start_ms = ? where activation_id = ? and provider_cycle_key = 'pag4100-50'
	`, baseCycleStart+4050*stepMS, actID); err != nil {
		t.Fatalf("mutate unseen cycle start later: %v", err)
	}

	seenIDs := make(map[int64]struct{}, totalCycles)
	for _, item := range p1.Cycles {
		seenIDs[item.CycleID] = struct{}{}
	}
	cursor := p1.NextCursor
	pages := 1
	for cursor != "" {
		pages++
		if pages > 200 {
			t.Fatalf("B6 4100 pagination exceeded 200 pages")
		}
		p, err := svc.QuotaHistory(ctx, QuotaHistoryRequest{
			Account:  pagAcct,
			Provider: "antigravity",
			Days:     90,
			Limit:    30,
			Cursor:   cursor,
		})
		if err != nil {
			t.Fatalf("B6 4100 page %d failed: %v", pages, err)
		}
		for _, item := range p.Cycles {
			if _, dup := seenIDs[item.CycleID]; dup {
				t.Fatalf("B6 4100 duplicate cycle ID %d on page %d after live boundary mutation", item.CycleID, pages)
			}
			seenIDs[item.CycleID] = struct{}{}
		}
		if !p.HasMore {
			cursor = ""
			break
		}
		cursor = p.NextCursor
	}
	if len(seenIDs) != totalCycles {
		t.Fatalf("B6 4100 collected %d unique cycles across %d pages, want %d", len(seenIDs), pages, totalCycles)
	}
}

func TestServiceQuotaHistoryRound5Regressions(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "quota-history-r5.sqlite"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	svc := New(st)

	nowMS := time.Now().UnixMilli()
	durSec := int64(5 * 3600)

	mkObs := func(id, key, provider, winID string, obsMS, startMS, endMS int64, rem float64) model.AccountQuotaObservationWrite {
		u := 100.0 - rem
		return model.AccountQuotaObservationWrite{
			Observation: model.AccountQuotaObservation{
				ObservationHash:   id,
				AccountKey:        key,
				Provider:          provider,
				Source:            "response_header",
				InventoryScopeKey: provider + ":main",
				InventoryMode:     "partial",
				ObservedAtMS:      obsMS,
				WindowCount:       1,
				CreatedAtMS:       obsMS,
			},
			Snapshots: []model.AccountQuotaSnapshot{{
				AccountKey:       key,
				Provider:         provider,
				ProviderWindowID: winID,
				WindowLabel:      winID,
				WindowKind:       "five_hour",
				WindowMode:       "fixed",
				ModelScopeKind:   "all",
				ModelScopeKey:    "",
				Source:           "response_header",
				ObservedAtMS:     obsMS,
				BoundaryAccuracy: "exact",
				CycleStartMS:     &startMS,
				CycleEndMS:       &endMS,
				DurationSeconds:  &durSec,
				RemainingPercent: new(rem),
				UsedPercent:      &u,
			}},
		}
	}

	// 1. B1 file-only partial archival: two conflicting accounts share a legacy file with EMPTY auth_index.
	//    Archive/delete ONLY the older account's row while leaving the newer account's row live.
	//    Because retained evidence skips empty auth_index, the verifier MUST STILL fail closed!
	fileOnlyTarget := QuotaHistoryAccountTarget{
		AuthFileSnapshot:     "codex-file-only-partial.json",
		AuthProviderSnapshot: "codex",
	}
	fileOnlyKey, _ := accountWindowUsageTargetKey(AccountWindowUsageTarget{
		AuthFileSnapshot:     fileOnlyTarget.AuthFileSnapshot,
		AuthProviderSnapshot: fileOnlyTarget.AuthProviderSnapshot,
	})
	cStart := nowMS - 4*3600_000
	cEnd := cStart + durSec*1000
	if err := st.QuotaSnapshots.InsertObservationWrites(ctx, []model.AccountQuotaObservationWrite{
		mkObs("r5-b1-1", fileOnlyKey, "codex", "five-hour", cStart+10_000, cStart, cEnd, 100.0),
		mkObs("r5-b1-2", fileOnlyKey, "codex", "five-hour", cStart+60_000, cStart, cEnd, 94.0),
	}); err != nil {
		t.Fatalf("insert file-only physical window: %v", err)
	}
	for _, row := range []struct {
		hash, ws, email string
		ts              int64
	}{
		{"r5-b1-old", "ws-file-a", "a-file@example.com", cStart + 15_000},
		{"r5-b1-new", "ws-file-b", "b-file@example.com", cStart + 45_000},
	} {
		if _, err := st.SQLDB().ExecContext(ctx, `insert into usage_events (
			event_hash, timestamp, timestamp_ms, provider, model, requested_model, resolved_model,
			auth_file_snapshot, auth_index, auth_provider_snapshot, auth_account_id_snapshot, account_snapshot,
			input_tokens, normalized_total_input_tokens, output_tokens, total_tokens, failed, created_at_ms
		) values (?, ?, ?, 'codex', 'gpt-5.4', 'gpt-5.4', 'gpt-5.4', ?, '', 'codex', ?, ?, 1000, 1000, 500, 1500, 0, ?)`,
			row.hash, time.UnixMilli(row.ts).UTC().Format(time.RFC3339), row.ts,
			fileOnlyTarget.AuthFileSnapshot, row.ws, row.email, row.ts); err != nil {
			t.Fatalf("insert file-only collision event: %v", err)
		}
	}
	if _, err := st.CatchUpCodexLegacyIdentityEvidence(ctx, 1000, nowMS); err != nil {
		t.Fatalf("CatchUpCodexLegacyIdentityEvidence: %v", err)
	}
	beforePartial, err := svc.QuotaHistory(ctx, QuotaHistoryRequest{Account: fileOnlyTarget, Provider: "codex", Days: 7})
	if err != nil || len(beforePartial.Windows) != 0 || len(beforePartial.Cycles) != 0 {
		t.Fatalf("B1 before partial archive must fail closed: err=%v win=%d cyc=%d", err, len(beforePartial.Windows), len(beforePartial.Cycles))
	}
	// Archive ONLY the older conflicting row (leaving the second account's row live!).
	if _, err := st.SQLDB().ExecContext(ctx, `delete from usage_events where event_hash = 'r5-b1-old'`); err != nil {
		t.Fatalf("delete older colliding row: %v", err)
	}
	if _, err := st.SQLDB().ExecContext(ctx, `insert into usage_archive_deleted_coverage_daily (utc_day, deleted_event_count, min_timestamp_ms, max_timestamp_ms) values (?, 1, ?, ?)`, (cStart+15_000)/(24*3600_000), cStart+15_000, cStart+15_000); err != nil {
		t.Fatalf("record archive deletion coverage: %v", err)
	}
	afterPartial, err := svc.QuotaHistory(ctx, QuotaHistoryRequest{Account: fileOnlyTarget, Provider: "codex", Days: 7})
	if err != nil {
		t.Fatalf("B1 after partial archive err: %v", err)
	}
	if len(afterPartial.Windows) != 0 || len(afterPartial.Cycles) != 0 {
		t.Fatalf("B1 file-only target after partial archive MUST still fail closed, got windows=%d cycles=%d", len(afterPartial.Windows), len(afterPartial.Cycles))
	}

	// 2. Lifecycle state serialization + truncated cursor continuation propagation (isolated store).
	st2, err := store.Open(filepath.Join(t.TempDir(), "quota-history-r5-state.sqlite"))
	if err != nil {
		t.Fatalf("store.Open st2: %v", err)
	}
	defer st2.Close()
	svc2 := New(st2)
	stateAcct := QuotaHistoryAccountTarget{
		AuthFileSnapshot:     "ag-state-r5.json",
		AuthIndex:            "idx-state-r5",
		AuthProviderSnapshot: "antigravity",
		AccountSnapshot:      "state-r5@example.com",
	}
	stateKey, _ := accountWindowUsageTargetKey(AccountWindowUsageTarget{
		AuthFileSnapshot:     stateAcct.AuthFileSnapshot,
		AuthIndex:            stateAcct.AuthIndex,
		AuthProviderSnapshot: stateAcct.AuthProviderSnapshot,
		AccountSnapshot:      stateAcct.AccountSnapshot,
	})
	c1Start := nowMS - 12*3600_000
	c1End := c1Start + durSec*1000
	c2Start := nowMS - 2*3600_000
	c2End := c2Start + durSec*1000
	if err := st2.QuotaSnapshots.InsertObservationWrites(ctx, []model.AccountQuotaObservationWrite{
		mkObs("r5-st-1", stateKey, "antigravity", "main", c1Start+10_000, c1Start, c1End, 100.0),
		mkObs("r5-st-2", stateKey, "antigravity", "main", c1Start+60_000, c1Start, c1End, 90.0),
		mkObs("r5-st-3", stateKey, "antigravity", "main", c2Start+10_000, c2Start, c2End, 100.0),
		mkObs("r5-st-4", stateKey, "antigravity", "main", c2Start+60_000, c2Start, c2End, 92.0),
	}); err != nil {
		t.Fatalf("insert state cycles: %v", err)
	}
	stRes, err := svc2.QuotaHistory(ctx, QuotaHistoryRequest{Account: stateAcct, Provider: "antigravity", Days: 7, Limit: 10})
	if err != nil || len(stRes.Cycles) != 2 {
		t.Fatalf("state query failed: err=%v cycles=%d", err, len(stRes.Cycles))
	}
	if stRes.Cycles[0].State != "active" || stRes.Cycles[1].State != "closed" {
		t.Fatalf("cycle list State lost lifecycle values: got [%q, %q], want [active, closed]", stRes.Cycles[0].State, stRes.Cycles[1].State)
	}

	// Truncated flag must survive cursor encoding/decoding AND propagate through continuation pages!
	truncCur, truncFlag, encErr := encodeQuotaHistoryCursor(nowMS-7*24*3600_000, nowMS, []int64{stRes.Cycles[1].CycleID}, true)
	if encErr != nil || !truncFlag || truncCur == "" {
		t.Fatalf("encodeQuotaHistoryCursor failed: cur=%q trunc=%v err=%v", truncCur, truncFlag, encErr)
	}
	decoded, err := decodeQuotaHistoryCursor(truncCur)
	if err != nil || decoded == nil || !decoded.Truncated || len(decoded.RemainingIDs) != 1 {
		t.Fatalf("truncated cursor round-trip failed: err=%v decoded=%+v", err, decoded)
	}
	contRes, err := svc2.QuotaHistory(ctx, QuotaHistoryRequest{
		Account:  stateAcct,
		Provider: "antigravity",
		Days:     7,
		Limit:    1,
		Cursor:   truncCur,
	})
	if err != nil || len(contRes.Cycles) != 1 || !contRes.CyclesTruncated || contRes.Cycles[0].State != "closed" {
		t.Fatalf("truncated continuation page failed: err=%v len=%d truncated=%v state=%q", err, len(contRes.Cycles), contRes.CyclesTruncated, func() string {
			if len(contRes.Cycles) == 0 {
				return ""
			}
			return contRes.Cycles[0].State
		}())
	}
}
