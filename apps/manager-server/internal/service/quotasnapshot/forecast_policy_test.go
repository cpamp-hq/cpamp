package quotasnapshot

import (
	"context"
	"math"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	quotasnapshotrepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/quotasnapshot"
)

func structValidUntilQuery(untilMS int64) quotasnapshotrepo.QuotaProjectionQuery {
	return quotasnapshotrepo.QuotaProjectionQuery{ValidUntilMS: untilMS}
}

func structValidFromQuery(fromMS int64) quotasnapshotrepo.QuotaProjectionQuery {
	return quotasnapshotrepo.QuotaProjectionQuery{ValidFromMS: fromMS}
}

func TestDeriveQuotaForecastPolicyDirectAndGuardCases(t *testing.T) {
	const (
		startMS = int64(1_700_000_000_000)
		durSec  = int64(5 * 3600)
		endMS   = startMS + durSec*1000
		nowMS   = startMS + 2*3600*1000
		obsMS   = startMS + 3600*1000
		pStart  = startMS - durSec*1000
		pEnd    = startMS
	)

	t.Run("inactive and pending_absent return unavailable window_inactive", func(t *testing.T) {
		for _, avail := range []string{"inactive", "pending_absent"} {
			got := deriveQuotaForecastPolicy("codex", Window{
				ProviderWindowID: "five-hour",
				WindowMode:       "fixed",
				Availability:     avail,
				ObservedAtMS:     obsMS,
				UsedPercent:      float64Pointer(25),
			}, nowMS)
			if got.Mode != model.QuotaForecastPolicyModeUnavailable || got.Reason != model.QuotaForecastPolicyReasonWindowInactive {
				t.Fatalf("availability=%s got=%+v", avail, got)
			}
		}
	})

	t.Run("stale or expired cycle returns unavailable window_stale", func(t *testing.T) {
		got := deriveQuotaForecastPolicy("codex", Window{
			ProviderWindowID: "five-hour",
			WindowMode:       "fixed",
			Availability:     "active",
			ObservedAtMS:     obsMS,
			CycleStartMS:     int64Pointer(startMS),
			CycleEndMS:       int64Pointer(nowMS),
			UsedPercent:      float64Pointer(25),
		}, nowMS)
		if got.Mode != model.QuotaForecastPolicyModeUnavailable || got.Reason != model.QuotaForecastPolicyReasonWindowStale {
			t.Fatalf("got=%+v", got)
		}
	})

	t.Run("future observation returns unavailable observation_in_future", func(t *testing.T) {
		got := deriveQuotaForecastPolicy("codex", Window{
			ProviderWindowID: "five-hour",
			WindowMode:       "fixed",
			Availability:     "active",
			ObservedAtMS:     nowMS + 1000,
			CycleStartMS:     int64Pointer(startMS),
			CycleEndMS:       int64Pointer(endMS),
			UsedPercent:      float64Pointer(25),
		}, nowMS)
		if got.Mode != model.QuotaForecastPolicyModeUnavailable || got.Reason != model.QuotaForecastPolicyReasonObservationInFuture {
			t.Fatalf("got=%+v", got)
		}
	})

	t.Run("non_window and unknown modes return unavailable unsupported_window", func(t *testing.T) {
		for _, mode := range []string{"", "unknown", "non_window"} {
			got := deriveQuotaForecastPolicy("workbuddy", Window{
				ProviderWindowID: "generic:summary:balance",
				WindowMode:       mode,
				Availability:     "active",
				ObservedAtMS:     obsMS,
				UsedPercent:      float64Pointer(30),
			}, nowMS)
			if got.Mode != model.QuotaForecastPolicyModeUnavailable || got.Reason != model.QuotaForecastPolicyReasonUnsupportedWindow {
				t.Fatalf("mode=%q got=%+v", mode, got)
			}
		}
	})

	t.Run("missing or invalid counter returns unavailable missing_counter", func(t *testing.T) {
		cases := []*float64{nil, float64Pointer(-0.1), float64Pointer(100.1), float64Pointer(math.NaN()), float64Pointer(math.Inf(1))}
		for _, used := range cases {
			got := deriveQuotaForecastPolicy("kimi", Window{
				ProviderWindowID: "kimi-5h",
				WindowMode:       "fixed",
				BoundaryAccuracy: "exact",
				Availability:     "active",
				ObservedAtMS:     obsMS,
				CycleStartMS:     int64Pointer(startMS),
				CycleEndMS:       int64Pointer(endMS),
				DurationSeconds:  int64Pointer(durSec),
				UsedPercent:      used,
			}, nowMS)
			if got.Mode != model.QuotaForecastPolicyModeUnavailable || got.Reason != model.QuotaForecastPolicyReasonMissingCounter {
				t.Fatalf("used=%v got=%+v", used, got)
			}
		}
	})

	t.Run("non-projection fixed window supports continuous and clean previous_only but rejects history_only", func(t *testing.T) {
		cleanPrev := &Cycle{
			ID:               1,
			State:            "closed",
			ScheduledStartMS: int64Pointer(pStart),
			ScheduledEndMS:   int64Pointer(pEnd),
			ActualStartMS:    pStart,
			ActualEndMS:      int64Pointer(pEnd),
			DurationSeconds:  int64Pointer(durSec),
			BoundaryAccuracy: "exact",
			EndReason:        "scheduled",
			ForecastEligible: true,
		}
		gotCont := deriveQuotaForecastPolicy("kimi", Window{
			ProviderWindowID: "kimi-5h",
			WindowMode:       "fixed",
			BoundaryAccuracy: "exact",
			Availability:     "active",
			ObservedAtMS:     obsMS,
			CycleStartMS:     int64Pointer(startMS),
			CycleEndMS:       int64Pointer(endMS),
			DurationSeconds:  int64Pointer(durSec),
			UsedPercent:      float64Pointer(12),
			PreviousCycle:    cleanPrev,
		}, nowMS)
		if gotCont.Mode != model.QuotaForecastPolicyModeContinuous || !gotCont.CleanPreviousEligible ||
			gotCont.CleanPreviousStartMS == nil || *gotCont.CleanPreviousStartMS != pStart {
			t.Fatalf("continuous kimi got=%+v", gotCont)
		}

		gotPrev := deriveQuotaForecastPolicy("kimi", Window{
			ProviderWindowID: "kimi-5h",
			WindowMode:       "fixed",
			BoundaryAccuracy: "exact",
			Availability:     "active",
			ObservedAtMS:     obsMS,
			CycleStartMS:     int64Pointer(startMS),
			CycleEndMS:       int64Pointer(endMS),
			DurationSeconds:  int64Pointer(durSec),
			UsedPercent:      float64Pointer(0.5),
			PreviousCycle:    cleanPrev,
		}, nowMS)
		if gotPrev.Mode != model.QuotaForecastPolicyModePreviousOnly ||
			gotPrev.Reason != model.QuotaForecastPolicyReasonCleanPreviousAvailable ||
			!gotPrev.CleanPreviousEligible {
			t.Fatalf("previous_only kimi got=%+v", gotPrev)
		}

		historyOnlyPrev := *cleanPrev
		historyOnlyPrev.HistoryOnly = true
		gotBlocked := deriveQuotaForecastPolicy("kimi", Window{
			ProviderWindowID: "kimi-5h",
			WindowMode:       "fixed",
			BoundaryAccuracy: "exact",
			Availability:     "active",
			ObservedAtMS:     obsMS,
			CycleStartMS:     int64Pointer(startMS),
			CycleEndMS:       int64Pointer(endMS),
			DurationSeconds:  int64Pointer(durSec),
			UsedPercent:      float64Pointer(0.5),
			PreviousCycle:    &historyOnlyPrev,
		}, nowMS)
		if gotBlocked.Mode != model.QuotaForecastPolicyModeRecalibrating ||
			gotBlocked.Reason != model.QuotaForecastPolicyReasonProgressBelowThreshold ||
			gotBlocked.CleanPreviousEligible {
			t.Fatalf("historyOnly prev must not be clean: got=%+v", gotBlocked)
		}
	})

	t.Run("rolling window stays unsupported_window matching existing web scope", func(t *testing.T) {
		got := deriveQuotaForecastPolicy("xai", Window{
			ProviderWindowID: "xai-rolling",
			WindowMode:       "rolling",
			Availability:     "active",
			ObservedAtMS:     obsMS,
			DurationSeconds:  int64Pointer(durSec),
			RemainingPercent: float64Pointer(50),
		}, nowMS)
		if got.Mode != model.QuotaForecastPolicyModeUnavailable || got.Reason != model.QuotaForecastPolicyReasonUnsupportedWindow {
			t.Fatalf("rolling must be unsupported_window: got=%+v", got)
		}
	})

	t.Run("zero observation timestamp and missing boundary fail closed", func(t *testing.T) {
		gotZeroObs := deriveQuotaForecastPolicy("kimi", Window{
			ProviderWindowID: "kimi-5h",
			WindowMode:       "fixed",
			BoundaryAccuracy: "exact",
			Availability:     "active",
			ObservedAtMS:     0,
			CycleStartMS:     int64Pointer(startMS),
			CycleEndMS:       int64Pointer(endMS),
			DurationSeconds:  int64Pointer(durSec),
			UsedPercent:      float64Pointer(15),
		}, nowMS)
		if gotZeroObs.Mode != model.QuotaForecastPolicyModeUnavailable || gotZeroObs.Reason != model.QuotaForecastPolicyReasonUnconfirmedBoundary {
			t.Fatalf("zero obs must be unavailable: got=%+v", gotZeroObs)
		}

		gotNoBounds := deriveQuotaForecastPolicy("kimi", Window{
			ProviderWindowID: "kimi-5h",
			WindowMode:       "fixed",
			BoundaryAccuracy: "exact",
			Availability:     "active",
			ObservedAtMS:     obsMS,
			UsedPercent:      float64Pointer(15),
		}, nowMS)
		if gotNoBounds.Mode != model.QuotaForecastPolicyModeUnavailable || gotNoBounds.Reason != model.QuotaForecastPolicyReasonUnconfirmedBoundary {
			t.Fatalf("missing bounds must be unavailable: got=%+v", gotNoBounds)
		}
	})

	t.Run("direct fixed window strictly enforces 1 percent threshold", func(t *testing.T) {
		for _, tc := range []struct {
			used float64
			mode string
		}{
			{0.999, model.QuotaForecastPolicyModeRecalibrating},
			{1.0, model.QuotaForecastPolicyModeContinuous},
		} {
			got := deriveQuotaForecastPolicy("kimi", Window{
				ProviderWindowID: "kimi-5h",
				WindowMode:       "fixed",
				BoundaryAccuracy: "exact",
				Availability:     "active",
				ObservedAtMS:     obsMS,
				CycleStartMS:     int64Pointer(startMS),
				CycleEndMS:       int64Pointer(endMS),
				DurationSeconds:  int64Pointer(durSec),
				UsedPercent:      float64Pointer(tc.used),
			}, nowMS)
			if got.Mode != tc.mode {
				t.Fatalf("used=%v want=%s got=%+v", tc.used, tc.mode, got)
			}
		}
	})

	t.Run("truncated accounting previous cycle is rejected as clean predecessor", func(t *testing.T) {
		truncStart := startMS - durSec*1000/2 // 50% duration < 90%
		got := deriveQuotaForecastPolicy("codex", Window{
			ProviderWindowID: "five-hour",
			WindowMode:       "fixed",
			BoundaryAccuracy: "exact",
			Availability:     "active",
			ObservedAtMS:     obsMS,
			CycleStartMS:     int64Pointer(startMS),
			CycleEndMS:       int64Pointer(endMS),
			DurationSeconds:  int64Pointer(durSec),
			UsedPercent:      float64Pointer(0.5),
			CurrentCycle: &Cycle{
				ID:               2,
				State:            "active",
				ScheduledStartMS: int64Pointer(startMS),
				ScheduledEndMS:   int64Pointer(endMS),
				ActualStartMS:    startMS,
				DurationSeconds:  int64Pointer(durSec),
				BoundaryAccuracy: "exact",
				ForecastEligible: true,
			},
			AccountingCycle: &model.AccountQuotaAccountingCycle{
				StartMS:         startMS,
				EndMS:           endMS,
				Complete:        true,
				PreviousStartMS: int64Pointer(truncStart),
				PreviousEndMS:   int64Pointer(startMS),
			},
			ForecastSegment: &model.AccountQuotaForecastSegment{
				StartMS:              startMS,
				BaselineObservedAtMS: startMS,
				BaselineUsedPercent:  0,
				ObservedAtMS:         obsMS,
				UsedPercent:          0.5,
				TransitionKind:       "scheduled",
				Eligible:             true,
			},
		}, nowMS)
		if got.CleanPreviousEligible || got.Mode != model.QuotaForecastPolicyModeRecalibrating ||
			got.Reason != model.QuotaForecastPolicyReasonProgressBelowThreshold {
			t.Fatalf("truncated prior must not be eligible: got=%+v", got)
		}
	})

	t.Run("counter_correction with <1 percent does not fall back to previous", func(t *testing.T) {
		got := deriveQuotaForecastPolicy("claude", Window{
			ProviderWindowID: "five-hour",
			WindowMode:       "fixed",
			BoundaryAccuracy: "derived",
			Availability:     "active",
			ObservedAtMS:     obsMS,
			CycleStartMS:     int64Pointer(startMS),
			CycleEndMS:       int64Pointer(endMS),
			DurationSeconds:  int64Pointer(durSec),
			UsedPercent:      float64Pointer(0.5),
			CurrentCycle: &Cycle{
				ID:               2,
				State:            "active",
				ScheduledStartMS: int64Pointer(startMS),
				ScheduledEndMS:   int64Pointer(endMS),
				ActualStartMS:    startMS,
				DurationSeconds:  int64Pointer(durSec),
				BoundaryAccuracy: "derived",
				ForecastEligible: true,
			},
			AccountingCycle: &model.AccountQuotaAccountingCycle{
				StartMS:         startMS,
				EndMS:           endMS,
				Complete:        true,
				PreviousStartMS: int64Pointer(pStart),
				PreviousEndMS:   int64Pointer(pEnd),
			},
			ForecastSegment: &model.AccountQuotaForecastSegment{
				StartMS:              startMS,
				BaselineObservedAtMS: startMS,
				BaselineUsedPercent:  0,
				ObservedAtMS:         obsMS,
				UsedPercent:          0.5,
				TransitionKind:       "counter_correction",
				Eligible:             true,
			},
		}, nowMS)
		if got.CleanPreviousEligible || got.Mode != model.QuotaForecastPolicyModeRecalibrating ||
			got.Reason != model.QuotaForecastPolicyReasonProgressBelowThreshold {
			t.Fatalf("counter_correction must not mark clean previous: got=%+v", got)
		}
	})

	t.Run("claude early_reset requires >=1pp delta before segment_delta", func(t *testing.T) {
		baseAt := startMS + 10*60*1000
		confirmedCycle := &Cycle{
			ID:               2,
			State:            "active",
			ScheduledStartMS: int64Pointer(startMS),
			ScheduledEndMS:   int64Pointer(endMS),
			ActualStartMS:    startMS,
			DurationSeconds:  int64Pointer(durSec),
			BoundaryAccuracy: "derived",
			ForecastEligible: true,
		}
		gotLow := deriveQuotaForecastPolicy("claude", Window{
			ProviderWindowID: "five-hour",
			WindowMode:       "fixed",
			BoundaryAccuracy: "derived",
			Availability:     "active",
			ObservedAtMS:     obsMS,
			CycleStartMS:     int64Pointer(startMS),
			CycleEndMS:       int64Pointer(endMS),
			DurationSeconds:  int64Pointer(durSec),
			UsedPercent:      float64Pointer(2.5),
			CurrentCycle:     confirmedCycle,
			AccountingCycle: &model.AccountQuotaAccountingCycle{
				StartMS:  startMS,
				EndMS:    endMS,
				Complete: true,
			},
			ForecastSegment: &model.AccountQuotaForecastSegment{
				StartMS:              baseAt,
				BaselineObservedAtMS: baseAt,
				BaselineUsedPercent:  2.0,
				ObservedAtMS:         obsMS,
				UsedPercent:          2.5, // delta = 0.5pp < 1.0pp even though forecast.go set Eligible=true
				TransitionKind:       "early_reset",
				Eligible:             true,
			},
		}, nowMS)
		if gotLow.Mode != model.QuotaForecastPolicyModeRecalibrating ||
			gotLow.Reason != model.QuotaForecastPolicyReasonAwaitingCounterDelta {
			t.Fatalf("claude early_reset delta=0.5pp must recalibrate: got=%+v", gotLow)
		}

		gotReady := deriveQuotaForecastPolicy("claude", Window{
			ProviderWindowID: "five-hour",
			WindowMode:       "fixed",
			BoundaryAccuracy: "derived",
			Availability:     "active",
			ObservedAtMS:     obsMS,
			CycleStartMS:     int64Pointer(startMS),
			CycleEndMS:       int64Pointer(endMS),
			DurationSeconds:  int64Pointer(durSec),
			UsedPercent:      float64Pointer(3.1),
			CurrentCycle:     confirmedCycle,
			AccountingCycle: &model.AccountQuotaAccountingCycle{
				StartMS:  startMS,
				EndMS:    endMS,
				Complete: true,
			},
			ForecastSegment: &model.AccountQuotaForecastSegment{
				StartMS:              baseAt,
				BaselineObservedAtMS: baseAt,
				BaselineUsedPercent:  2.0,
				ObservedAtMS:         obsMS,
				UsedPercent:          3.1, // delta = 1.1pp >= 1.0pp
				TransitionKind:       "early_reset",
				Eligible:             true,
			},
		}, nowMS)
		if gotReady.Mode != model.QuotaForecastPolicyModeSegmentDelta ||
			gotReady.BaselineObservedAtMS == nil || *gotReady.BaselineObservedAtMS != baseAt ||
			gotReady.BaselineUsedPercent == nil || *gotReady.BaselineUsedPercent != 2.0 {
			t.Fatalf("claude early_reset delta=1.1pp must be segment_delta: got=%+v", gotReady)
		}
	})
}

func TestQuotaForecastPolicyServiceEndToEndScenarios(t *testing.T) {
	t.Run("Codex regular, <1% clean previous, early_reset (A4 off), and IncludePreviousPeriodEvidence parity", func(t *testing.T) {
		const dur = int64(5 * 3600)
		const id = "five-hour"
		c1Start := projectionTestBase
		c1End := c1Start + dur*1000
		c2Start := c1End
		c2End := c2Start + dur*1000
		s := newQuotaSnapshotTestService(t, c2End+projectionTestHour)
		a := projectionTestAccount("codex")

		// Cycle 1: full scheduled period with >= 1% usage -> continuous, no clean previous yet.
		writeProjectionObservation(t, s, a, id, "five_hour", "", "response_header", "exact", c1Start+10*60*1000, c1Start, dur, float64Pointer(10))
		writeProjectionObservation(t, s, a, id, "five_hour", "", "response_header", "exact", c1End-10*60*1000, c1Start, dur, float64Pointer(80))
		w1 := queryProjection(t, s, a, c1End-5*60*1000, id)
		if w1.ForecastPolicy == nil || w1.ForecastPolicy.Mode != model.QuotaForecastPolicyModeContinuous ||
			w1.ForecastPolicy.CleanPreviousEligible || w1.ForecastPolicy.TransitionKind != "scheduled" {
			t.Fatalf("cycle 1 policy = %+v", w1.ForecastPolicy)
		}

		// Cycle 2 at 0% on Codex is a provisional zero boundary in lifecycle.go ->
		// previous_only with reason=idle_zero_previous_available and clean prior cycle 1.
		writeProjectionObservation(t, s, a, id, "five_hour", "", "api_query", "exact", c2Start+60*1000, c2Start, dur, float64Pointer(0))
		w2Full := queryProjection(t, s, a, c2Start+2*60*1000, id)
		if w2Full.ForecastPolicy == nil || w2Full.ForecastPolicy.Mode != model.QuotaForecastPolicyModePreviousOnly ||
			w2Full.ForecastPolicy.Reason != model.QuotaForecastPolicyReasonIdleZeroPrevious ||
			w2Full.ForecastPolicy.TransitionKind != "provisional" ||
			!w2Full.ForecastPolicy.CleanPreviousEligible ||
			w2Full.ForecastPolicy.CleanPreviousStartMS == nil || *w2Full.ForecastPolicy.CleanPreviousStartMS != c1Start ||
			w2Full.ForecastPolicy.CleanPreviousEndMS == nil || *w2Full.ForecastPolicy.CleanPreviousEndMS != c1End {
			t.Fatalf("cycle 2 0%% policy = %+v", w2Full.ForecastPolicy)
		}

		// Also verify scheduled non-provisional <1% (0.5%) -> clean_previous_available on Claude.
		claudeAcc := projectionTestAccount("claude")
		writeProjectionObservation(t, s, claudeAcc, id, "five_hour", "", "api_query", "exact", c1Start+10*60*1000, c1Start, dur, float64Pointer(10))
		writeProjectionObservation(t, s, claudeAcc, id, "five_hour", "", "api_query", "exact", c1End-10*60*1000, c1Start, dur, float64Pointer(80))
		writeProjectionObservation(t, s, claudeAcc, id, "five_hour", "", "api_query", "exact", c2Start+60*1000, c2Start, dur, float64Pointer(0.5))
		wClaudeSub := queryProjection(t, s, claudeAcc, c2Start+2*60*1000, id)
		if wClaudeSub.ForecastPolicy == nil || wClaudeSub.ForecastPolicy.Mode != model.QuotaForecastPolicyModePreviousOnly ||
			wClaudeSub.ForecastPolicy.Reason != model.QuotaForecastPolicyReasonCleanPreviousAvailable ||
			wClaudeSub.ForecastPolicy.TransitionKind != "scheduled" ||
			!wClaudeSub.ForecastPolicy.CleanPreviousEligible ||
			wClaudeSub.ForecastPolicy.CleanPreviousStartMS == nil || *wClaudeSub.ForecastPolicy.CleanPreviousStartMS != c1Start ||
			wClaudeSub.ForecastPolicy.CleanPreviousEndMS == nil || *wClaudeSub.ForecastPolicy.CleanPreviousEndMS != c1End {
			t.Fatalf("claude cycle 2 0.5%% policy = %+v", wClaudeSub.ForecastPolicy)
		}

		// Verify IncludePreviousPeriodEvidence=false yields identical ForecastPolicy!
		skip := false
		resLight, err := s.Query(context.Background(), QueryRequest{
			Accounts:                      []QueryAccount{a},
			NowMS:                         c2Start + 2*60*1000,
			IncludePreviousPeriodEvidence: &skip,
		})
		if err != nil || len(resLight.Items) != 1 || len(resLight.Items[0].Windows) != 1 {
			t.Fatalf("light query failed: %+v, %v", resLight, err)
		}
		pLight := resLight.Items[0].Windows[0].ForecastPolicy
		if pLight == nil || pLight.Mode != w2Full.ForecastPolicy.Mode ||
			pLight.Reason != w2Full.ForecastPolicy.Reason ||
			pLight.CleanPreviousEligible != w2Full.ForecastPolicy.CleanPreviousEligible ||
			*pLight.CleanPreviousStartMS != *w2Full.ForecastPolicy.CleanPreviousStartMS ||
			*pLight.CleanPreviousEndMS != *w2Full.ForecastPolicy.CleanPreviousEndMS {
			t.Fatalf("light vs full ForecastPolicy mismatch: light=%+v full=%+v", pLight, w2Full.ForecastPolicy)
		}

		// Anchor cycle 2 with a real 5% observation, then early reset 2 hours into cycle 2.
		writeProjectionObservation(t, s, a, id, "five_hour", "", "response_header", "exact", c2Start+10*60*1000, c2Start, dur, float64Pointer(5))
		c3Start := c2Start + 2*projectionTestHour
		writeProjectionObservation(t, s, a, id, "five_hour", "", "response_header", "exact", c3Start+60*1000, c3Start, dur, float64Pointer(0.5))
		w3Low := queryProjection(t, s, a, c3Start+2*60*1000, id)
		if w3Low.ForecastPolicy == nil || w3Low.ForecastPolicy.Mode != model.QuotaForecastPolicyModeRecalibrating ||
			w3Low.ForecastPolicy.Reason != model.QuotaForecastPolicyReasonProgressBelowThreshold ||
			w3Low.ForecastPolicy.TransitionKind != "early_reset" || w3Low.ForecastPolicy.CleanPreviousEligible {
			t.Fatalf("codex early_reset 0.5%% policy = %+v", w3Low.ForecastPolicy)
		}

		// Early reset reaches 12% -> continuous (origin-anchored early_reset), A4 still OFF.
		writeProjectionObservation(t, s, a, id, "five_hour", "", "response_header", "exact", c3Start+10*60*1000, c3Start, dur, float64Pointer(12))
		w3Ready := queryProjection(t, s, a, c3Start+11*60*1000, id)
		if w3Ready.ForecastPolicy == nil || w3Ready.ForecastPolicy.Mode != model.QuotaForecastPolicyModeContinuous ||
			w3Ready.ForecastPolicy.TransitionKind != "early_reset" || w3Ready.ForecastPolicy.CleanPreviousEligible {
			t.Fatalf("codex early_reset 12%% policy = %+v", w3Ready.ForecastPolicy)
		}
	})

	t.Run("Claude reset card 100->2 with clean prior stays recalibrating until >=1pp then segment_delta", func(t *testing.T) {
		const dur = int64(7 * 24 * 3600)
		const id = "seven-day"
		w1Start := projectionTestBase
		w1End := w1Start + dur*1000
		w2Start := w1End
		w2End := w2Start + dur*1000
		s := newQuotaSnapshotTestService(t, w2End+projectionTestHour)
		a := projectionTestAccount("claude")

		// Clean complete prior week (w1).
		writeProjectionObservation(t, s, a, id, "weekly", "", "api_query", "exact", w1Start+projectionTestHour, w1Start, dur, float64Pointer(5))
		writeProjectionObservation(t, s, a, id, "weekly", "", "api_query", "exact", w1End-projectionTestHour, w1Start, dur, float64Pointer(90))

		// Week 2 hits 100%, then same-deadline reset card drops to 2%.
		writeProjectionObservation(t, s, a, id, "weekly", "", "api_query", "exact", w2Start+projectionTestHour, w2Start, dur, float64Pointer(10))
		writeProjectionObservation(t, s, a, id, "weekly", "", "api_query", "exact", w2Start+4*24*projectionTestHour, w2Start, dur, float64Pointer(100))
		resetAt := w2Start + 5*24*projectionTestHour
		writeProjectionObservation(t, s, a, id, "weekly", "", "api_query", "exact", resetAt, w2Start, dur, float64Pointer(2))

		wAtReset := queryProjection(t, s, a, resetAt+60*1000, id)
		if wAtReset.ForecastPolicy == nil ||
			wAtReset.ForecastPolicy.Mode != model.QuotaForecastPolicyModeRecalibrating ||
			wAtReset.ForecastPolicy.Reason != model.QuotaForecastPolicyReasonAwaitingCounterDelta ||
			wAtReset.ForecastPolicy.TransitionKind != "quota_refill" ||
			wAtReset.ForecastPolicy.CleanPreviousEligible {
			t.Fatalf("claude reset card at 2%% must recalibrate with A4 off: %+v", wAtReset.ForecastPolicy)
		}

		// Sub-1pp post-reset move (2% -> 2.5%) stays recalibrating.
		writeProjectionObservation(t, s, a, id, "weekly", "", "api_query", "exact", resetAt+projectionTestHour, w2Start, dur, float64Pointer(2.5))
		wSubDelta := queryProjection(t, s, a, resetAt+projectionTestHour+60*1000, id)
		if wSubDelta.ForecastPolicy == nil ||
			wSubDelta.ForecastPolicy.Mode != model.QuotaForecastPolicyModeRecalibrating ||
			wSubDelta.ForecastPolicy.Reason != model.QuotaForecastPolicyReasonAwaitingCounterDelta ||
			wSubDelta.ForecastPolicy.CleanPreviousEligible {
			t.Fatalf("claude reset card at 2.5%% must stay recalibrating: %+v", wSubDelta.ForecastPolicy)
		}

		// Post-reset move reaches 6% (delta = 4pp >= 1pp) -> segment_delta anchored at resetAt/2%.
		obs6At := resetAt + 2*projectionTestHour
		writeProjectionObservation(t, s, a, id, "weekly", "", "api_query", "exact", obs6At, w2Start, dur, float64Pointer(6))
		wDelta := queryProjection(t, s, a, obs6At+60*1000, id)
		if wDelta.ForecastPolicy == nil ||
			wDelta.ForecastPolicy.Mode != model.QuotaForecastPolicyModeSegmentDelta ||
			wDelta.ForecastPolicy.TransitionKind != "quota_refill" ||
			wDelta.ForecastPolicy.CleanPreviousEligible ||
			wDelta.ForecastPolicy.BaselineObservedAtMS == nil || *wDelta.ForecastPolicy.BaselineObservedAtMS != resetAt ||
			wDelta.ForecastPolicy.BaselineUsedPercent == nil || *wDelta.ForecastPolicy.BaselineUsedPercent != 2.0 ||
			wDelta.ForecastPolicy.UsedPercent == nil || *wDelta.ForecastPolicy.UsedPercent != 6.0 {
			t.Fatalf("claude reset card at 6%% must be segment_delta: %+v", wDelta.ForecastPolicy)
		}
	})

	t.Run("Antigravity PHX same-deadline refill 16.63->0->0.00018->6.32", func(t *testing.T) {
		const dur = int64(7 * 24 * 3600)
		const id = "gemini-models:gemini-models-weekly"
		start := projectionTestBase
		end := start + dur*1000
		s := newQuotaSnapshotTestService(t, end+projectionTestHour)
		a := projectionTestAccount("antigravity")

		writeProjectionObservation(t, s, a, id, "weekly", "gemini", "api_query", "exact", start+projectionTestHour, start, dur, float64Pointer(16.63))
		refillAt := start + 2*24*projectionTestHour
		writeProjectionObservation(t, s, a, id, "weekly", "gemini", "api_query", "exact", refillAt, start, dur, float64Pointer(0))
		writeProjectionObservation(t, s, a, id, "weekly", "gemini", "api_query", "exact", refillAt+30*60*1000, start, dur, float64Pointer(0.00018))

		wStuck := queryProjection(t, s, a, refillAt+projectionTestHour, id)
		if wStuck.ForecastPolicy == nil ||
			wStuck.ForecastPolicy.Mode != model.QuotaForecastPolicyModeRecalibrating ||
			wStuck.ForecastPolicy.Reason != model.QuotaForecastPolicyReasonAwaitingCounterDelta ||
			wStuck.ForecastPolicy.CleanPreviousEligible {
			t.Fatalf("antigravity 0.00018%% policy = %+v", wStuck.ForecastPolicy)
		}

		recoverAt := refillAt + 4*projectionTestHour
		writeProjectionObservation(t, s, a, id, "weekly", "gemini", "api_query", "exact", recoverAt, start, dur, float64Pointer(6.32))
		wRec := queryProjection(t, s, a, recoverAt+60*1000, id)
		if wRec.ForecastPolicy == nil ||
			wRec.ForecastPolicy.Mode != model.QuotaForecastPolicyModeSegmentDelta ||
			wRec.ForecastPolicy.BaselineObservedAtMS == nil || *wRec.ForecastPolicy.BaselineObservedAtMS != refillAt ||
			wRec.ForecastPolicy.BaselineUsedPercent == nil || *wRec.ForecastPolicy.BaselineUsedPercent != 0 ||
			wRec.ForecastPolicy.UsedPercent == nil || *wRec.ForecastPolicy.UsedPercent != 6.32 {
			t.Fatalf("antigravity 6.32%% policy = %+v", wRec.ForecastPolicy)
		}
	})

	t.Run("Generic plugin #1667 non-window and unknown windows stay unavailable while confirmed fixed works", func(t *testing.T) {
		const dur = int64(5 * 3600)
		start := projectionTestBase
		end := start + dur*1000
		now := start + projectionTestHour
		s := newQuotaSnapshotTestService(t, end)
		acc := QueryAccount{
			RowKey:   "workbuddy:1",
			Provider: "workbuddy",
			Account: AccountTarget{
				AuthFileSnapshot:     "workbuddy.json",
				AuthProviderSnapshot: "workbuddy",
				AuthIndex:            "wb-1",
				AccountSnapshot:      "wb@example.com",
			},
		}
		if _, err := s.Write(context.Background(), WriteRequest{
			Entries: []WriteEntry{{
				RowKey:   acc.RowKey,
				Provider: acc.Provider,
				Account:  acc.Account,
				Observation: &ObservationInput{
					Source:            "api_query",
					InventoryScopeKey: "generic-plugin:workbuddy-quota",
					InventoryMode:     "complete",
					ObservedAtMS:      start + 30*60*1000,
				},
				Windows: []WindowInput{
					{
						ProviderWindowID: "generic:bucket:chat:5h",
						WindowKind:       "5h",
						WindowMode:       "unknown",
						ModelScopeKind:   "family",
						ModelScopeKey:    "Chat",
						Source:           "api_query",
						ObservedAtMS:     start + 30*60*1000,
						BoundaryAccuracy: "unknown",
						UsedPercent:      float64Pointer(30),
					},
					{
						ProviderWindowID: "generic:summary:balance",
						WindowKind:       "summary",
						WindowMode:       "non_window",
						ModelScopeKind:   "feature",
						ModelScopeKey:    "Balance",
						Source:           "api_query",
						ObservedAtMS:     start + 30*60*1000,
						BoundaryAccuracy: "unknown",
						UsedValue:        float64Pointer(12.5),
					},
					{
						ProviderWindowID: "generic:fixed:pro:5h",
						WindowKind:       "five_hour",
						WindowMode:       "fixed",
						ModelScopeKind:   "all",
						Source:           "api_query",
						ObservedAtMS:     start + 30*60*1000,
						BoundaryAccuracy: "exact",
						CycleStartMS:     int64Pointer(start),
						CycleEndMS:       int64Pointer(end),
						DurationSeconds:  int64Pointer(dur),
						UsedPercent:      float64Pointer(18),
					},
				},
			}},
		}); err != nil {
			t.Fatalf("write generic plugin: %v", err)
		}

		res, err := s.Query(context.Background(), QueryRequest{Accounts: []QueryAccount{acc}, NowMS: now})
		if err != nil || len(res.Items) != 1 || len(res.Items[0].Windows) != 3 {
			t.Fatalf("query generic plugin: %+v, %v", res, err)
		}
		byID := make(map[string]Window, 3)
		for _, w := range res.Items[0].Windows {
			byID[w.ProviderWindowID] = w
		}
		if p := byID["generic:bucket:chat:5h"].ForecastPolicy; p == nil || p.Mode != model.QuotaForecastPolicyModeUnavailable || p.Reason != model.QuotaForecastPolicyReasonUnsupportedWindow {
			t.Fatalf("unknown bucket policy = %+v", p)
		}
		if p := byID["generic:summary:balance"].ForecastPolicy; p == nil || p.Mode != model.QuotaForecastPolicyModeUnavailable || p.Reason != model.QuotaForecastPolicyReasonUnsupportedWindow {
			t.Fatalf("summary balance policy = %+v", p)
		}
		if p := byID["generic:fixed:pro:5h"].ForecastPolicy; p == nil || p.Mode != model.QuotaForecastPolicyModeContinuous || p.UsedPercent == nil || *p.UsedPercent != 18 {
			t.Fatalf("confirmed fixed generic policy = %+v", p)
		}
	})

	t.Run("Codex #1587 stale predecessor header does not break active continuous policy", func(t *testing.T) {
		const dur = int64(5 * 3600)
		const id = "five-hour"
		c1Start := projectionTestBase
		c1End := c1Start + dur*1000
		c2Start := c1End
		c2End := c2Start + dur*1000
		s := newQuotaSnapshotTestService(t, c2End+projectionTestHour)
		a := projectionTestAccount("codex")

		writeProjectionObservation(t, s, a, id, "five_hour", "", "response_header", "exact", c1Start+10*60*1000, c1Start, dur, float64Pointer(25))
		writeProjectionObservation(t, s, a, id, "five_hour", "", "response_header", "exact", c1End-5*60*1000, c1Start, dur, float64Pointer(95))
		writeProjectionObservation(t, s, a, id, "five_hour", "", "response_header", "exact", c2Start+5*60*1000, c2Start, dur, float64Pointer(4))
		// Late stale predecessor header from cycle 1 arrives after cycle 2 started.
		writeProjectionObservation(t, s, a, id, "five_hour", "", "response_header", "exact", c2Start+6*60*1000, c1Start, dur, float64Pointer(99))
		writeProjectionObservation(t, s, a, id, "five_hour", "", "response_header", "exact", c2Start+10*60*1000, c2Start, dur, float64Pointer(8))

		w := queryProjection(t, s, a, c2Start+11*60*1000, id)
		if w.ForecastPolicy == nil ||
			w.ForecastPolicy.Mode != model.QuotaForecastPolicyModeContinuous ||
			w.ForecastPolicy.CycleStartMS == nil || *w.ForecastPolicy.CycleStartMS != c2Start ||
			w.ForecastPolicy.UsedPercent == nil || *w.ForecastPolicy.UsedPercent != 8 {
			t.Fatalf("codex #1587 stale predecessor policy = %+v", w.ForecastPolicy)
		}
	})

	t.Run("Codex provisional idle-zero rollover exposes idle_zero_previous_available when clean prior exists", func(t *testing.T) {
		const dur = int64(5 * 3600)
		c1Start := projectionTestBase
		c1End := c1Start + dur*1000
		obsAt := c1End + 5*60*1000
		nowMS := obsAt + 60*1000
		got := deriveQuotaForecastPolicy("codex", Window{
			ProviderWindowID: "five-hour",
			WindowMode:       "fixed",
			BoundaryAccuracy: "unknown",
			Availability:     "active",
			ObservedAtMS:     obsAt,
			CycleStartMS:     int64Pointer(obsAt),
			CycleEndMS:       int64Pointer(obsAt + dur*1000),
			DurationSeconds:  int64Pointer(dur),
			UsedPercent:      float64Pointer(0),
			CurrentCycle: &Cycle{
				ID:               2,
				State:            "active",
				ActualStartMS:    obsAt,
				DurationSeconds:  int64Pointer(dur),
				BoundaryAccuracy: "unknown",
				ForecastEligible: false,
			},
			PreviousCycle: &Cycle{
				ID:               1,
				State:            "closed",
				ScheduledStartMS: int64Pointer(c1Start),
				ScheduledEndMS:   int64Pointer(c1End),
				ActualStartMS:    c1Start,
				ActualEndMS:      int64Pointer(c1End),
				DurationSeconds:  int64Pointer(dur),
				BoundaryAccuracy: "exact",
				EndReason:        "scheduled",
				ForecastEligible: true,
			},
			ForecastSegment: &model.AccountQuotaForecastSegment{
				StartMS:              obsAt,
				BaselineObservedAtMS: obsAt,
				BaselineUsedPercent:  0,
				ObservedAtMS:         obsAt,
				UsedPercent:          0,
				TransitionKind:       "provisional",
				Eligible:             false,
				Reason:               "unconfirmed_boundary",
			},
		}, nowMS)
		if got.Mode != model.QuotaForecastPolicyModePreviousOnly ||
			got.Reason != model.QuotaForecastPolicyReasonIdleZeroPrevious ||
			got.TransitionKind != "provisional" ||
			!got.CleanPreviousEligible ||
			got.CleanPreviousStartMS == nil || *got.CleanPreviousStartMS != c1Start ||
			got.CleanPreviousEndMS == nil || *got.CleanPreviousEndMS != c1End {
			t.Fatalf("codex idle-zero policy = %+v", got)
		}
	})

	t.Run("Codex same-ms counter conflict (80 vs 2 and 80 vs 0.5) blocks continuous and previous_only and idle_zero", func(t *testing.T) {
		const dur = int64(5 * 3600)
		const id = "five-hour"
		c1Start := projectionTestBase
		c1End := c1Start + dur*1000
		c2Start := c1End
		c2End := c2Start + dur*1000
		conflictAt := c2Start + 30*60*1000
		s := newQuotaSnapshotTestService(t, c2End+projectionTestHour)
		a := projectionTestAccount("codex")

		// Clean prior cycle 1 so previous_only would be tempting if not blocked.
		writeProjectionObservation(t, s, a, id, "five_hour", "", "response_header", "exact", c1Start+10*60*1000, c1Start, dur, float64Pointer(10))
		writeProjectionObservation(t, s, a, id, "five_hour", "", "response_header", "exact", c1End-10*60*1000, c1Start, dur, float64Pointer(80))

		// Cycle 2 receives conflicting 80% and 2% at the exact same timestamp and boundary.
		writeProjectionObservation(t, s, a, id, "five_hour", "", "api_query", "exact", conflictAt, c2Start, dur, float64Pointer(80))
		writeProjectionObservation(t, s, a, id, "five_hour", "", "response_header", "exact", conflictAt, c2Start, dur, float64Pointer(2))
		wConflict := queryProjection(t, s, a, conflictAt+60*1000, id)
		if wConflict.CurrentCycle == nil || wConflict.CurrentCycle.ForecastEligible {
			t.Fatalf("expected CurrentCycle.ForecastEligible=false after same-ms conflict: %+v", wConflict.CurrentCycle)
		}
		if wConflict.ForecastPolicy == nil ||
			wConflict.ForecastPolicy.Mode != model.QuotaForecastPolicyModeRecalibrating ||
			wConflict.ForecastPolicy.Reason != model.QuotaForecastPolicyReasonConflictingCounter ||
			wConflict.ForecastPolicy.CleanPreviousEligible {
			t.Fatalf("codex same-ms 80/2 conflict must recalibrate and block previous: %+v", wConflict.ForecastPolicy)
		}

		// Subsequent sliding 0% on a confirmed conflicted cycle MUST NOT trigger idle_zero_previous_available.
		writeProjectionObservation(t, s, a, id, "five_hour", "", "api_query", "exact", conflictAt+5*60*1000, conflictAt+5*60*1000, dur, float64Pointer(0))
		wZeroAfterConflict := queryProjection(t, s, a, conflictAt+6*60*1000, id)
		if wZeroAfterConflict.ForecastPolicy == nil ||
			wZeroAfterConflict.ForecastPolicy.Mode == model.QuotaForecastPolicyModePreviousOnly ||
			wZeroAfterConflict.ForecastPolicy.Mode == model.QuotaForecastPolicyModeContinuous ||
			wZeroAfterConflict.ForecastPolicy.CleanPreviousEligible {
			t.Fatalf("sliding zero after confirmed conflicted cycle must not grant previous_only/continuous: %+v", wZeroAfterConflict.ForecastPolicy)
		}

		// Also verify same-ms 80% vs 0.5% on a fresh account with clean prior does NOT open previous_only.
		aLow := QueryAccount{RowKey: "codex-low-conflict", Provider: "codex", Account: AccountTarget{
			AuthFileSnapshot: "codex-low.json", AuthProviderSnapshot: "codex",
			AuthIndex: "codex-low", AccountSnapshot: "low@example.com",
		}}
		writeProjectionObservation(t, s, aLow, id, "five_hour", "", "response_header", "exact", c1Start+10*60*1000, c1Start, dur, float64Pointer(10))
		writeProjectionObservation(t, s, aLow, id, "five_hour", "", "response_header", "exact", c1End-10*60*1000, c1Start, dur, float64Pointer(80))
		writeProjectionObservation(t, s, aLow, id, "five_hour", "", "api_query", "exact", conflictAt, c2Start, dur, float64Pointer(80))
		writeProjectionObservation(t, s, aLow, id, "five_hour", "", "response_header", "exact", conflictAt, c2Start, dur, float64Pointer(0.5))
		wLowConflict := queryProjection(t, s, aLow, conflictAt+60*1000, id)
		if wLowConflict.ForecastPolicy == nil ||
			wLowConflict.ForecastPolicy.Mode != model.QuotaForecastPolicyModeRecalibrating ||
			wLowConflict.ForecastPolicy.CleanPreviousEligible {
			t.Fatalf("codex same-ms 80/0.5 conflict must not grant previous_only: %+v", wLowConflict.ForecastPolicy)
		}
	})

	t.Run("Antigravity non-projected fixed sub-window stays recalibrating after early_reset", func(t *testing.T) {
		const dur = int64(5 * 3600)
		const id = "custom-subwindow-5h"
		c1Start := projectionTestBase
		c1End := c1Start + dur*1000
		resetAt := c1Start + 2*projectionTestHour
		c2Start := resetAt - 10*60*1000 // shifted deadline -> early_reset with non-scheduled actualStart
		s := newQuotaSnapshotTestService(t, c1End+dur*1000)
		a := projectionTestAccount("antigravity")

		writeProjectionObservation(t, s, a, id, "five_hour", "custom", "api_query", "exact", c1Start+30*60*1000, c1Start, dur, float64Pointer(80))
		writeProjectionObservation(t, s, a, id, "five_hour", "custom", "api_query", "exact", resetAt, c2Start, dur, float64Pointer(2))
		writeProjectionObservation(t, s, a, id, "five_hour", "custom", "api_query", "exact", resetAt+15*60*1000, c2Start, dur, float64Pointer(5))

		w := queryProjection(t, s, a, resetAt+20*60*1000, id)
		if w.ForecastPolicy == nil ||
			w.ForecastPolicy.Mode != model.QuotaForecastPolicyModeRecalibrating ||
			w.ForecastPolicy.Reason != model.QuotaForecastPolicyReasonAwaitingCounterDelta ||
			w.ForecastPolicy.CleanPreviousEligible {
			t.Fatalf("non-projected antigravity window after early_reset must recalibrate: %+v", w.ForecastPolicy)
		}
	})

	t.Run("Claude newer metadata-only header uses quota FieldSource observation time", func(t *testing.T) {
		const dur = int64(5 * 3600)
		const id = "five-hour"
		start := projectionTestBase
		end := start + dur*1000
		at := start + projectionTestHour
		s := newQuotaSnapshotTestService(t, end+projectionTestHour)
		a := projectionTestAccount("claude")

		writeProjectionObservation(t, s, a, id, "five_hour", "", "api_query", "derived", at, start, dur, float64Pointer(20))
		writeProjectionObservation(t, s, a, id, "five_hour", "", "response_header", "derived", at, start, dur, float64Pointer(3))
		writeProjectionObservation(t, s, a, id, "five_hour", "", "api_query", "derived", at+1000, start, dur, float64Pointer(21))
		writeProjectionObservation(t, s, a, id, "five_hour", "", "api_query", "derived", at+2000, start, dur, float64Pointer(23))
		// Newer metadata-only header (nil UsedPercent) advances w.ObservedAtMS to at+3000 while quota stays at at+2000.
		writeProjectionObservation(t, s, a, id, "five_hour", "", "response_header", "derived", at+3000, start, dur, nil)

		// Query at now = at+2500: metadata-only header at+3000 is slightly ahead of now,
		// while quota FieldSource and ForecastSegment are at at+2000 <= now.
		w := queryProjection(t, s, a, at+2500, id)
		if w.ObservedAtMS != at+3000 || w.FieldSources["quota"].ObservedAtMS != at+2000 {
			t.Fatalf("unexpected observation timestamps: w=%d quota=%d", w.ObservedAtMS, w.FieldSources["quota"].ObservedAtMS)
		}
		if w.ForecastPolicy == nil ||
			w.ForecastPolicy.Mode != model.QuotaForecastPolicyModeSegmentDelta ||
			w.ForecastPolicy.ObservedAtMS != at+2000 ||
			w.ForecastPolicy.BaselineObservedAtMS == nil || *w.ForecastPolicy.BaselineObservedAtMS != at+1000 ||
			w.ForecastPolicy.UsedPercent == nil || *w.ForecastPolicy.UsedPercent != 23 {
			t.Fatalf("claude newer metadata header ahead of now must still follow quota time: %+v", w.ForecastPolicy)
		}

		// When quota itself is ahead of now (now = at+1500 < at+2000), fail closed as observation_in_future.
		wFutureQuota := queryProjection(t, s, a, at+1500, id)
		if wFutureQuota.ForecastPolicy == nil ||
			wFutureQuota.ForecastPolicy.Mode != model.QuotaForecastPolicyModeUnavailable ||
			wFutureQuota.ForecastPolicy.Reason != model.QuotaForecastPolicyReasonObservationInFuture {
			t.Fatalf("future quota observation must fail closed: %+v", wFutureQuota.ForecastPolicy)
		}
	})

	t.Run("Codex idle-zero blocks ancestor-bridged or out-of-era predecessors", func(t *testing.T) {
		const dur = int64(5 * 3600)
		c1Start := projectionTestBase
		c1End := c1Start + dur*1000
		obsAt := c1End + 5*60*1000
		nowMS := obsAt + 60*1000

		basePrev := &Cycle{
			ID:               1,
			ActivationID:     10,
			State:            "closed",
			ScheduledStartMS: int64Pointer(c1Start),
			ScheduledEndMS:   int64Pointer(c1End),
			ActualStartMS:    c1Start,
			ActualEndMS:      int64Pointer(c1End),
			DurationSeconds:  int64Pointer(dur),
			BoundaryAccuracy: "exact",
			EndReason:        "scheduled",
			ForecastEligible: true,
		}
		baseSeg := &model.AccountQuotaForecastSegment{
			StartMS:              obsAt,
			BaselineObservedAtMS: obsAt,
			BaselineUsedPercent:  0,
			ObservedAtMS:         obsAt,
			UsedPercent:          0,
			TransitionKind:       "provisional",
			Eligible:             false,
			Reason:               "unconfirmed_boundary",
		}

		// Case 1: Ancestor-bridged window (CurrentCycle == nil and ValidUntilMS > 0).
		gotAncestor := deriveQuotaForecastPolicy("codex", Window{
			ProviderWindowID: "five-hour",
			WindowMode:       "fixed",
			BoundaryAccuracy: "unknown",
			Availability:     "active",
			ObservedAtMS:     obsAt,
			CycleStartMS:     int64Pointer(obsAt),
			CycleEndMS:       int64Pointer(obsAt + dur*1000),
			DurationSeconds:  int64Pointer(dur),
			UsedPercent:      float64Pointer(0),
			PreviousCycle:    basePrev,
			ForecastSegment:  baseSeg,
			projectionQuery:  structValidUntilQuery(obsAt + 1000),
		}, nowMS)
		if gotAncestor.Mode != model.QuotaForecastPolicyModeRecalibrating || gotAncestor.CleanPreviousEligible {
			t.Fatalf("ancestor-bridged idle-zero must not grant previous_only: %+v", gotAncestor)
		}

		// Case 2: Predecessor starts before lineage era ValidFromMS.
		gotPreEra := deriveQuotaForecastPolicy("codex", Window{
			ProviderWindowID: "five-hour",
			WindowMode:       "fixed",
			BoundaryAccuracy: "unknown",
			Availability:     "active",
			ObservedAtMS:     obsAt,
			CycleStartMS:     int64Pointer(obsAt),
			CycleEndMS:       int64Pointer(obsAt + dur*1000),
			DurationSeconds:  int64Pointer(dur),
			UsedPercent:      float64Pointer(0),
			CurrentCycle: &Cycle{
				ID:               2,
				ActivationID:     10,
				State:            "active",
				ActualStartMS:    obsAt,
				DurationSeconds:  int64Pointer(dur),
				BoundaryAccuracy: "unknown",
				ForecastEligible: false,
			},
			PreviousCycle:   basePrev,
			ForecastSegment: baseSeg,
			projectionQuery: structValidFromQuery(c1Start + 60*1000),
		}, nowMS)
		if gotPreEra.Mode != model.QuotaForecastPolicyModeRecalibrating || gotPreEra.CleanPreviousEligible {
			t.Fatalf("pre-era predecessor must not grant idle-zero previous_only: %+v", gotPreEra)
		}
	})

	t.Run("Generic plugin #1667 same-window switch A->B and late A response follow B only", func(t *testing.T) {
		const dur = int64(5 * 3600)
		const sharedWinID = "generic:fixed:pro:5h"
		start := projectionTestBase
		end := start + dur*1000
		now := start + projectionTestHour
		s := newQuotaSnapshotTestService(t, end+dur*1000)
		acc := QueryAccount{
			RowKey:   "workbuddy:switch",
			Provider: "workbuddy",
			Account: AccountTarget{
				AuthFileSnapshot:     "workbuddy-switch.json",
				AuthProviderSnapshot: "workbuddy",
				AuthIndex:            "wb-switch",
				AccountSnapshot:      "switch@example.com",
			},
		}
		// 1. Plugin A writes shared window at t1 with 40%.
		if _, err := s.Write(context.Background(), WriteRequest{
			Entries: []WriteEntry{{
				RowKey: acc.RowKey, Provider: acc.Provider, Account: acc.Account,
				Observation: &ObservationInput{Source: "api_query", SourceObservationID: "obs-a-1", InventoryScopeKey: "generic-plugin:plugin-a", InventoryMode: "partial", ObservedAtMS: start + 10*60*1000},
				Windows: []WindowInput{{
					ProviderWindowID: sharedWinID, WindowKind: "five_hour", WindowMode: "fixed",
					ModelScopeKind: "all", Source: "api_query", ObservedAtMS: start + 10*60*1000,
					BoundaryAccuracy: "exact", CycleStartMS: int64Pointer(start), CycleEndMS: int64Pointer(end),
					DurationSeconds: int64Pointer(dur), UsedPercent: float64Pointer(40),
				}},
			}},
		}); err != nil {
			t.Fatalf("write plugin A: %v", err)
		}
		// 2. Plugin B takes over same window ID at t2 with 18%.
		if _, err := s.Write(context.Background(), WriteRequest{
			Entries: []WriteEntry{{
				RowKey: acc.RowKey, Provider: acc.Provider, Account: acc.Account,
				Observation: &ObservationInput{Source: "api_query", SourceObservationID: "obs-b-1", InventoryScopeKey: "generic-plugin:plugin-b", InventoryMode: "partial", ObservedAtMS: start + 30*60*1000},
				Windows: []WindowInput{{
					ProviderWindowID: sharedWinID, WindowKind: "five_hour", WindowMode: "fixed",
					ModelScopeKind: "all", Source: "api_query", ObservedAtMS: start + 30*60*1000,
					BoundaryAccuracy: "exact", CycleStartMS: int64Pointer(start), CycleEndMS: int64Pointer(end),
					DurationSeconds: int64Pointer(dur), UsedPercent: float64Pointer(18),
				}},
			}},
		}); err != nil {
			t.Fatalf("write plugin B: %v", err)
		}
		// 3. Late Plugin A response (t1+5m < t2) arrives with 95% and must not overwrite B.
		if _, err := s.Write(context.Background(), WriteRequest{
			Entries: []WriteEntry{{
				RowKey: acc.RowKey, Provider: acc.Provider, Account: acc.Account,
				Observation: &ObservationInput{Source: "api_query", SourceObservationID: "obs-a-late", InventoryScopeKey: "generic-plugin:plugin-a", InventoryMode: "partial", ObservedAtMS: start + 15*60*1000},
				Windows: []WindowInput{{
					ProviderWindowID: sharedWinID, WindowKind: "five_hour", WindowMode: "fixed",
					ModelScopeKind: "all", Source: "api_query", ObservedAtMS: start + 15*60*1000,
					BoundaryAccuracy: "exact", CycleStartMS: int64Pointer(start), CycleEndMS: int64Pointer(end),
					DurationSeconds: int64Pointer(dur), UsedPercent: float64Pointer(95),
				}},
			}},
		}); err != nil {
			t.Fatalf("write late plugin A: %v", err)
		}

		res, err := s.Query(context.Background(), QueryRequest{Accounts: []QueryAccount{acc}, NowMS: now})
		if err != nil || len(res.Items) != 1 {
			t.Fatalf("query after plugin switch: %+v, %v", res, err)
		}
		foundB := false
		for _, w := range res.Items[0].Windows {
			if w.ProviderWindowID == sharedWinID && w.InventoryScopeKey == "generic-plugin:plugin-b" {
				foundB = true
				// Mid-cycle handover from plugin A(40%) -> plugin B(18%) marks the
				// current cycle ForecastEligible=false; policy must stay recalibrating
				// while strictly following plugin B's observation/value (never A's 40/95).
				if w.ActivationGeneration != 2 {
					t.Fatalf("plugin B activation_generation = %d, want 2", w.ActivationGeneration)
				}
				if w.ForecastPolicy == nil ||
					w.ForecastPolicy.Mode != model.QuotaForecastPolicyModeRecalibrating ||
					w.ForecastPolicy.ObservedAtMS != start+30*60*1000 ||
					w.ForecastPolicy.UsedPercent == nil || *w.ForecastPolicy.UsedPercent != 18 {
					t.Fatalf("plugin B mid-cycle handover policy must recalibrate on B(18%%): %+v", w.ForecastPolicy)
				}
			}
			if w.ProviderWindowID == sharedWinID && w.InventoryScopeKey == "generic-plugin:plugin-a" {
				t.Fatalf("stale plugin A window leaked into active query result: %+v", w)
			}
		}
		if !foundB {
			t.Fatalf("expected plugin B window %q to be returned: %+v", sharedWinID, res.Items[0].Windows)
		}

		// 4. Next clean cycle under Plugin B becomes continuous.
		nextStart := end
		nextEnd := nextStart + dur*1000
		if _, err := s.Write(context.Background(), WriteRequest{
			Entries: []WriteEntry{{
				RowKey: acc.RowKey, Provider: acc.Provider, Account: acc.Account,
				Observation: &ObservationInput{Source: "api_query", SourceObservationID: "obs-b-2", InventoryScopeKey: "generic-plugin:plugin-b", InventoryMode: "partial", ObservedAtMS: nextStart + 10*60*1000},
				Windows: []WindowInput{{
					ProviderWindowID: sharedWinID, WindowKind: "five_hour", WindowMode: "fixed",
					ModelScopeKind: "all", Source: "api_query", ObservedAtMS: nextStart + 10*60*1000,
					BoundaryAccuracy: "exact", CycleStartMS: int64Pointer(nextStart), CycleEndMS: int64Pointer(nextEnd),
					DurationSeconds: int64Pointer(dur), UsedPercent: float64Pointer(22),
				}},
			}},
		}); err != nil {
			t.Fatalf("write plugin B next cycle: %v", err)
		}
		resNext, err := s.Query(context.Background(), QueryRequest{Accounts: []QueryAccount{acc}, NowMS: nextStart + 20*60*1000})
		if err != nil || len(resNext.Items) != 1 || len(resNext.Items[0].Windows) != 1 {
			t.Fatalf("query plugin B next cycle: %+v, %v", resNext, err)
		}
		wNext := resNext.Items[0].Windows[0]
		if wNext.InventoryScopeKey != "generic-plugin:plugin-b" || wNext.ForecastPolicy == nil ||
			wNext.ForecastPolicy.Mode != model.QuotaForecastPolicyModeContinuous ||
			wNext.ForecastPolicy.UsedPercent == nil || *wNext.ForecastPolicy.UsedPercent != 22 {
			t.Fatalf("plugin B clean next cycle policy = %+v", wNext.ForecastPolicy)
		}
	})

	t.Run("Lineage ancestor conflicted predecessor bridged onto new 0.5% credential stays recalibrating", func(t *testing.T) {
		const dur = int64(5 * 3600)
		const id = "five-hour"
		c1Start := projectionTestBase
		c1End := c1Start + dur*1000
		c2Start := c1End
		c2End := c2Start + dur*1000
		conflictAt := c1Start + 30*60*1000
		cutoffMS := c1End + 2*60*1000
		s := newQuotaSnapshotTestService(t, c2End+projectionTestHour)

		oldAcc := QueryAccount{
			RowKey:   "codex-old",
			Provider: "codex",
			Account: AccountTarget{
				AuthFileSnapshot:     "codex-old.json",
				AuthProviderSnapshot: "codex",
				AuthIndex:            "auth-old",
				AccountSnapshot:      "shared@example.com",
			},
		}
		newAcc := QueryAccount{
			RowKey:   "codex-new",
			Provider: "codex",
			Account: AccountTarget{
				AuthFileSnapshot:     "codex-new.json",
				AuthProviderSnapshot: "codex",
				AuthIndex:            "auth-new",
				AccountSnapshot:      "shared@example.com",
			},
		}

		// 1. Old credential has a same-ms counter conflict (80% vs 2%) in c1, then
		//    closes c1 as scheduled via an idle 0% rollover before cutoffMS.
		writeProjectionObservation(t, s, oldAcc, id, "five_hour", "", "api_query", "exact", conflictAt, c1Start, dur, float64Pointer(80))
		writeProjectionObservation(t, s, oldAcc, id, "five_hour", "", "response_header", "exact", conflictAt, c1Start, dur, float64Pointer(2))
		writeProjectionObservation(t, s, oldAcc, id, "five_hour", "", "api_query", "exact", c1End+60*1000, c1End+60*1000, dur, float64Pointer(0))

		// 2. Link old -> new with active lineage era [c1Start, cutoffMS].
		insertActiveLineageLink(
			t, s, "codex",
			oldAcc.Account.AuthIndex, oldAcc.Account.AuthFileSnapshot,
			newAcc.Account.AuthIndex, newAcc.Account.AuthFileSnapshot,
			oldAcc.Account.AccountSnapshot, "", "",
			c1Start, cutoffMS,
		)

		// 3. New credential writes its first confirmed fixed cycle c2 at 0.5% (no local PreviousCycle).
		writeProjectionObservation(t, s, newAcc, id, "five_hour", "", "response_header", "exact", cutoffMS+60*1000, c2Start, dur, float64Pointer(0.5))

		w := queryProjection(t, s, newAcc, cutoffMS+2*60*1000, id)
		// Legacy PreviousCycle and backward-compatible AccountingCycle bridge remain
		// preserved while ForecastPolicy explicitly rejects the unverified ancestor.
		if w.PreviousCycle == nil || w.PreviousCycle.ActualStartMS != c1Start {
			t.Fatalf("expected bridged ancestor PreviousCycle for history display: %+v", w.PreviousCycle)
		}
		if w.AccountingCycle == nil || w.AccountingCycle.PreviousStartMS == nil || *w.AccountingCycle.PreviousStartMS != c1Start ||
			w.AccountingCycle.PreviousEndMS == nil || *w.AccountingCycle.PreviousEndMS != c1End {
			t.Fatalf("expected backward-compatible AccountingCycle previous bridge to remain intact: %+v", w.AccountingCycle)
		}
		// ForecastPolicy MUST NOT treat the unverified as-of ancestor predecessor as clean.
		if w.ForecastPolicy == nil ||
			w.ForecastPolicy.Mode != model.QuotaForecastPolicyModeRecalibrating ||
			w.ForecastPolicy.Reason != model.QuotaForecastPolicyReasonProgressBelowThreshold ||
			w.ForecastPolicy.CleanPreviousEligible {
			t.Fatalf("ancestor-bridged conflicted prior must not grant previous_only/clean_previous: %+v", w.ForecastPolicy)
		}
	})
}
