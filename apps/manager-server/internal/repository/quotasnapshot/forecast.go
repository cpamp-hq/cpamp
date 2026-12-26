package quotasnapshot

import (
	"math"
	"sort"
	"strings"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
)

const (
	projectionRoundingJitterMS = int64(1000) // integer response-header seconds versus API milliseconds
	projectionDeltaPP          = 1.0
	projectionPercentEpsilon   = 1e-7
)

func projectionProvider(s model.AccountQuotaSnapshot) bool {
	switch s.Provider {
	case "codex", "claude":
		return true
	case "antigravity":
		id := strings.ToLower(s.ProviderWindowID)
		return strings.HasPrefix(id, "gemini-") || strings.HasPrefix(id, "claude-")
	default:
		return false
	}
}

func (t *projectionTrack) jitterMS() int64 {
	if t.selected.Provider == "codex" {
		return quotaBoundaryJitterMS
	}
	return projectionRoundingJitterMS
}

func validProjectionCycle(c projectionCycle) bool {
	return c.ScheduledStartMS != nil && c.ScheduledEndMS != nil && c.DurationSeconds != nil &&
		*c.ScheduledStartMS > 0 && *c.ScheduledEndMS > *c.ScheduledStartMS && *c.DurationSeconds > 0 &&
		(c.BoundaryAccuracy == "exact" || c.BoundaryAccuracy == "derived")
}

func (t *projectionTrack) samePeriod(a, b projectionCycle) bool {
	return validProjectionCycle(a) && validProjectionCycle(b) && *a.DurationSeconds == *b.DurationSeconds &&
		absInt64(*a.ScheduledEndMS-*b.ScheduledEndMS) <= t.jitterMS() &&
		absInt64(*a.ScheduledStartMS-*b.ScheduledStartMS) <= t.jitterMS()
}

func (t *projectionTrack) partitionCycles() {
	if len(t.cycles) == 0 || !projectionProvider(t.selected) || t.query.CurrentCycleID == 0 {
		return
	}
	head := t.cycles[0]
	if head.ID != t.query.CurrentCycleID || head.ID != t.selected.CycleID || !validProjectionCycle(head) ||
		absInt64(*head.ScheduledEndMS-t.query.CurrentEndMS) > t.jitterMS() ||
		(head.ActualEndMS != nil && t.selected.ObservedAtMS >= *head.ActualEndMS) ||
		(head.firstObservedMS > t.selected.ObservedAtMS) ||
		t.selected.ObservedAtMS >= *head.ScheduledEndMS ||
		t.selected.ObservedAtMS < head.ActualStartMS-t.jitterMS() {
		return
	}
	// A Codex rollover is a new accounting cycle, never an in-period refill.
	// Do not replay a high-volume week of per-request header observations.
	if t.selected.Provider == "codex" {
		t.currentCount = 1
		return
	}
	t.currentCount = 1
	for t.currentCount < len(t.cycles) && t.samePeriod(head, t.cycles[t.currentCount]) {
		if t.currentCount == projectionCycleLimit {
			t.incomplete = true
			return
		}
		if !t.contiguousFragment(t.cycles[t.currentCount], t.cycles[t.currentCount-1]) {
			t.incomplete = true
		}
		t.currentCount++
	}
	if previous := t.previousHead(); previous != nil && validProjectionCycle(*previous) &&
		previous.EndReason == "scheduled" && previous.ActualEndMS != nil &&
		*previous.DurationSeconds == *head.DurationSeconds &&
		absInt64(*previous.ActualEndMS-*previous.ScheduledEndMS) <= t.jitterMS() &&
		absInt64(*previous.ScheduledEndMS-t.cycles[t.currentCount-1].ActualStartMS) <= t.jitterMS() {
		t.previousCount = 1
		for i := t.currentCount + 1; i < len(t.cycles) && t.samePeriod(*previous, t.cycles[i]); i++ {
			if i == projectionCycleLimit {
				t.previousIncomplete = true
				break
			}
			if !t.contiguousFragment(t.cycles[i], t.cycles[i-1]) {
				t.previousIncomplete = true
			}
			t.previousCount++
		}
	}
}

func (t *projectionTrack) contiguousFragment(older, newer projectionCycle) bool {
	return (older.EndReason == "early_reset" || older.EndReason == "provider_reset") && older.ActualEndMS != nil &&
		absInt64(*older.ActualEndMS-newer.ActualStartMS) <= t.jitterMS()
}

func (t *projectionTrack) previousHead() *projectionCycle {
	if t.currentCount < len(t.cycles) {
		return &t.cycles[t.currentCount]
	}
	return nil
}

func confirmedProjectionBoundary(s model.AccountQuotaSnapshot, anchoredZero bool) bool {
	return isReliableLifecycleBoundary(s) && (anchoredZero || !isProvisionalZeroCodexBoundary(s)) &&
		*s.CycleStartMS > 0 && *s.CycleEndMS > *s.CycleStartMS && *s.DurationSeconds > 0 &&
		s.ObservedAtMS < *s.CycleEndMS
}

func projectionUsed(s model.AccountQuotaSnapshot) (float64, bool) {
	var used float64
	if s.UsedPercent != nil {
		used = *s.UsedPercent
	} else if s.RemainingPercent != nil {
		used = 100 - *s.RemainingPercent
	} else {
		return 0, false
	}
	return used, !math.IsNaN(used) && used >= 0 && used <= 100
}

func (t *projectionTrack) project() QuotaProjection {
	used, hasCounter := projectionUsed(t.selected)
	if !projectionProvider(t.selected) {
		return QuotaProjection{}
	}
	var out QuotaProjection
	if hasCounter {
		out.Forecast = &model.AccountQuotaForecastSegment{
			StartMS: t.selected.ObservedAtMS, BaselineObservedAtMS: t.selected.ObservedAtMS, BaselineUsedPercent: used,
			ObservedAtMS: t.selected.ObservedAtMS, UsedPercent: used, TransitionKind: "provisional", Reason: "unconfirmed_boundary",
		}
	}
	if t.currentCount == 0 {
		return out
	}
	early := false
	if p := t.previousHead(); p != nil && validProjectionCycle(*p) && t.contiguousFragment(*p, t.cycles[t.currentCount-1]) &&
		*p.ScheduledEndMS > t.cycles[t.currentCount-1].ActualStartMS &&
		*t.cycles[0].ScheduledEndMS > *p.ScheduledEndMS+t.jitterMS() && *t.cycles[0].DurationSeconds == *p.DurationSeconds {
		early = true
	}
	if t.selected.Provider == "codex" {
		c := t.cycles[0]
		start := c.ActualStartMS
		if !hasCounter || !confirmedProjectionBoundary(t.selected, hasAnchoredZeroCycleKey(c.ProviderCycleKey)) ||
			start <= 0 || start < t.query.ValidFromMS || (t.query.ValidUntilMS > 0 && t.query.CurrentEndMS > t.query.ValidUntilMS) ||
			absInt64(*t.selected.CycleEndMS-t.query.CurrentEndMS) > t.jitterMS() || *t.selected.DurationSeconds != *c.DurationSeconds ||
			absInt64(start-*c.ScheduledStartMS) > t.jitterMS() || absInt64(start-*t.selected.CycleStartMS) > t.jitterMS() ||
			(start != *c.ScheduledStartMS && t.selected.Source != "response_header" && c.BoundaryAccuracy != "exact") {
			return out
		}
		out.Accounting = &model.AccountQuotaAccountingCycle{StartMS: start, EndMS: t.query.CurrentEndMS, Complete: true}
		kind := "scheduled"
		if early {
			kind = "early_reset"
		} else if p := t.previousHead(); p != nil && validProjectionCycle(*p) && p.EndReason == "scheduled" && p.ActualEndMS != nil &&
			*p.DurationSeconds == *c.DurationSeconds && p.ActualStartMS >= t.query.ValidFromMS &&
			absInt64(p.ActualStartMS-*p.ScheduledStartMS) <= t.jitterMS() && absInt64(*p.ActualEndMS-*p.ScheduledEndMS) <= t.jitterMS() &&
			absInt64(*p.ActualEndMS-start) <= t.jitterMS() {
			out.Accounting.PreviousStartMS, out.Accounting.PreviousEndMS = &p.ActualStartMS, p.ActualEndMS
		}
		out.Forecast = &model.AccountQuotaForecastSegment{StartMS: start, BaselineObservedAtMS: start,
			ObservedAtMS: t.selected.ObservedAtMS, UsedPercent: used, TransitionKind: kind, Eligible: t.selected.ObservedAtMS >= start}
		return out
	}
	current := t.readPeriod(t.cycles[:t.currentCount], t.samples, t.incomplete, early, t.selected.ID)
	if current.accounting == nil {
		return out
	}
	out.Accounting = current.accounting
	if current.forecast != nil {
		out.Forecast = current.forecast
	}
	// The active period's end is the one actually returned by field selection.
	out.Accounting.EndMS = t.query.CurrentEndMS
	if t.previousCount > 0 && out.Accounting.Complete && !early {
		previous := t.readPeriod(t.cycles[t.currentCount:t.currentCount+t.previousCount], t.previousSamples, t.previousIncomplete, false, 0)
		if p := previous.accounting; p != nil && p.Complete && p.RefillCount == 0 && !previous.discontinuous &&
			absInt64(p.EndMS-out.Accounting.StartMS) <= t.jitterMS() && p.StartMS < out.Accounting.StartMS {
			out.Accounting.PreviousStartMS = &p.StartMS
			out.Accounting.PreviousEndMS = &p.EndMS
		}
	}
	return out
}

type projectionPeriod struct {
	accounting    *model.AccountQuotaAccountingCycle
	forecast      *model.AccountQuotaForecastSegment
	discontinuous bool
}

func (t *projectionTrack) readPeriod(cycles []projectionCycle, samples []projectionSample, incomplete, early bool, selectedID int64) projectionPeriod {
	head, oldest := cycles[0], cycles[len(cycles)-1]
	end := *head.ScheduledEndMS
	byID := make(map[int64]projectionCycle, len(cycles))
	for _, c := range cycles {
		byID[c.ID] = c
		if c.firstObservedMS == 0 || c.firstObservedMS < t.query.ValidFromMS {
			incomplete = true
		}
	}
	fits := func(s projectionSample) bool {
		c, attached := byID[s.CycleID]
		return !s.canonicalized && confirmedProjectionBoundary(s.AccountQuotaSnapshot, attached && hasAnchoredZeroCycleKey(c.ProviderCycleKey)) &&
			*s.DurationSeconds == *head.DurationSeconds && absInt64(*s.CycleEndMS-end) <= t.jitterMS() &&
			absInt64(*s.CycleStartMS-*head.ScheduledStartMS) <= t.jitterMS() &&
			*s.CycleStartMS-s.ObservedAtMS <= t.jitterMS()
	}
	// A cycle row alone (in particular a legacy sliding Codex zero) is not
	// an anchor. Find the earliest retained, confirmed geometry for this period.
	var earliestStart int64
	seenOldest := false
	for _, s := range samples {
		if !s.late && fits(s) {
			if earliestStart == 0 || *s.CycleStartMS < earliestStart {
				earliestStart = *s.CycleStartMS
			}
			if s.CycleID == oldest.ID && s.ObservedAtMS == oldest.firstObservedMS {
				seenOldest = true
			}
		}
	}
	if earliestStart == 0 {
		return projectionPeriod{}
	}
	start := earliestStart
	if early {
		start = oldest.ActualStartMS
	}
	if start <= 0 || start >= end || (t.query.ValidFromMS != 0 && start < t.query.ValidFromMS) ||
		(t.query.ValidUntilMS != 0 && end > t.query.ValidUntilMS) {
		return projectionPeriod{}
	}
	if !seenOldest || (!early && oldest.ActualStartMS-earliestStart > t.jitterMS()) {
		incomplete = true
	}
	// A prior period must be a full period, not the shortened tail of an
	// earlier reset or a period whose first fragment has gone missing.
	if selectedID == 0 && absInt64((end-start)/1000-*head.DurationSeconds) > t.jitterMS()/1000 {
		incomplete = true
	}
	p := projectionPeriod{accounting: &model.AccountQuotaAccountingCycle{StartMS: start, EndMS: end, Complete: !incomplete}}
	segment := model.AccountQuotaForecastSegment{StartMS: start, BaselineObservedAtMS: start, TransitionKind: "scheduled"}
	if early {
		segment.TransitionKind = "early_reset"
	}
	if incomplete {
		segment.TransitionKind = "counter_discontinuity"
	}
	var last forecastPoint
	// A changed expiry starts new accounting, but Claude and Antigravity
	// report the first counter at detection, not at an independent zero point.
	needBaseline := incomplete || early
	seenFragments := make(map[int64]bool, len(cycles))
	sort.Slice(samples, func(i, j int) bool {
		if samples[i].ObservedAtMS != samples[j].ObservedAtMS {
			return samples[i].ObservedAtMS < samples[j].ObservedAtMS
		}
		return samples[i].ID < samples[j].ID
	})
	for i := 0; i < len(samples); {
		j := i + 1
		for j < len(samples) && samples[j].ObservedAtMS == samples[i].ObservedAtMS {
			j++
		}
		point, conflict := t.counterPoint(samples[i:j], fits, byID, selectedID)
		i = j
		if conflict {
			p.accounting.Complete = false
			p.discontinuous, needBaseline = true, true
			last = forecastPoint{}
		}
		if !point.exists {
			continue
		}
		if conflict || !point.usable || point.at < start || point.at >= end {
			p.accounting.Complete = false
			p.discontinuous, needBaseline = true, true
			last = forecastPoint{}
			setForecastBaseline(&segment, point, "counter_discontinuity")
			publishForecast(&segment, &p, point, false, "conflicting_or_unconfirmed_counter")
			continue
		}
		newFragment := point.cycle != 0 && !seenFragments[point.cycle]
		if newFragment && point.real {
			seenFragments[point.cycle] = true
		}
		drop := last.used - point.used
		switch {
		case needBaseline:
			if !point.confirmed || !point.real {
				publishForecast(&segment, &p, point, false, "unconfirmed_baseline")
				continue
			}
			setForecastBaseline(&segment, point, segment.TransitionKind)
			needBaseline = false
		case last.exists && drop >= projectionDeltaPP-projectionPercentEpsilon:
			if t.selected.Provider != "codex" && last.real && last.confirmed && point.real && point.confirmed {
				setForecastBaseline(&segment, point, "quota_refill")
				p.accounting.RefillCount++
				// A later correction or rebaseline must not mutate this timestamp.
				at := point.at
				p.accounting.LastRefillAtMS = &at
			} else {
				p.accounting.Complete = false
				p.discontinuous = true
				setForecastBaseline(&segment, point, "counter_discontinuity")
				needBaseline = !point.real || !point.confirmed
			}
		case newFragment && point.cycle != oldest.ID && last.cycle != point.cycle && point.real:
			// Stored split without a confirmed chronological drop: do not
			// silently blend both sides or infer a refill from the split alone.
			p.accounting.Complete = false
			p.discontinuous = true
			setForecastBaseline(&segment, point, "counter_discontinuity")
			needBaseline = !point.confirmed
		case last.exists && drop > projectionPercentEpsilon && segment.TransitionKind == "scheduled":
			// A small correction does not move the synthetic P0 baseline.
			segment.TransitionKind = "counter_correction"
		}
		if point.real {
			last = point
		} else if !last.exists || math.Abs(last.used-point.used) >= projectionDeltaPP-projectionPercentEpsilon {
			// Material movement from a delayed sample cannot be used to
			// establish chronology for a subsequent refill.
			last = point
		}
		minimum := projectionPercentEpsilon
		if segment.TransitionKind == "quota_refill" || segment.TransitionKind == "counter_discontinuity" {
			minimum = projectionDeltaPP - projectionPercentEpsilon
		}
		eligible := !needBaseline && point.at > segment.BaselineObservedAtMS && (point.used == 100 || point.used-segment.BaselineUsedPercent >= minimum)
		// Counter ambiguity is recoverable; gaps in the actual cycle chain are not.
		if eligible && p.discontinuous && !incomplete && point.confirmed && point.real {
			p.accounting.Complete = true
		}
		publishForecast(&segment, &p, point, eligible, "insufficient_counter_delta")
	}
	return p
}

type forecastPoint struct {
	at, cycle                                 int64
	used                                      float64
	exists, real, usable, confirmed, selected bool
}

func (t *projectionTrack) counterPoint(samples []projectionSample, fits func(projectionSample) bool, cycles map[int64]projectionCycle, selectedID int64) (forecastPoint, bool) {
	var point forecastPoint
	var firstBoundary *model.AccountQuotaSnapshot
	low, high := 101.0, -1.0
	conflict := false
	for _, s := range samples {
		c, attached := cycles[s.CycleID]
		confirmed := fits(s)
		if confirmedProjectionBoundary(s.AccountQuotaSnapshot, attached && hasAnchoredZeroCycleKey(c.ProviderCycleKey)) {
			if firstBoundary != nil && (*firstBoundary.DurationSeconds != *s.DurationSeconds ||
				absInt64(*firstBoundary.CycleEndMS-*s.CycleEndMS) > t.jitterMS() ||
				absInt64(*firstBoundary.CycleStartMS-*s.CycleStartMS) > t.jitterMS()) {
				conflict = true
			}
			firstBoundary = &s.AccountQuotaSnapshot
			conflict = conflict || !confirmed
		}
		used, ok := projectionUsed(s.AccountQuotaSnapshot)
		if !ok {
			continue
		}
		low, high = min(low, used), max(high, used)
		// An attached Claude header may report progress without timing.
		// It can advance a known segment but cannot prove a refill or anchor.
		progressOnly := t.selected.Provider == "claude" && s.Source == "response_header" && attached &&
			s.CycleStartMS == nil && s.CycleEndMS == nil
		candidate := forecastPoint{at: s.ObservedAtMS, cycle: s.CycleID, used: used, exists: true, real: !s.late,
			usable: confirmed || progressOnly, confirmed: confirmed, selected: s.ID == selectedID}
		if !point.exists || candidate.selected || (!point.selected && betterForecastPoint(candidate, point)) {
			point = candidate
		}
	}
	return point, conflict || high-low >= projectionDeltaPP-projectionPercentEpsilon
}

func betterForecastPoint(a, b forecastPoint) bool {
	if a.real != b.real {
		return a.real
	}
	if a.confirmed != b.confirmed {
		return a.confirmed
	}
	return a.usable || !b.usable
}

func setForecastBaseline(s *model.AccountQuotaForecastSegment, p forecastPoint, kind string) {
	s.StartMS, s.BaselineObservedAtMS, s.BaselineUsedPercent = p.at, p.at, p.used
	s.TransitionKind = kind
}

func publishForecast(s *model.AccountQuotaForecastSegment, period *projectionPeriod, p forecastPoint, eligible bool, reason string) {
	if !p.selected {
		return
	}
	result := *s
	result.ObservedAtMS, result.UsedPercent, result.Eligible = p.at, p.used, eligible
	if !eligible {
		result.Reason = reason
	}
	period.forecast = &result
}
