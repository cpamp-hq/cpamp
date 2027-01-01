package monitoring

import (
	"math"
	"sort"
	"strings"
)

const (
	quotaPercentEpsilon      = 1e-6
	quotaSinglePointEpsilon  = 1e-4
	minQuotaGapThresholdMS   = int64(2 * 60 * 60 * 1000)  // 2h
	maxQuotaGapThresholdMS   = int64(72 * 60 * 60 * 1000) // 72h
	defaultRollingGapMS      = int64(6 * 60 * 60 * 1000)  // 6h
	maxCurveRenderPoints     = 400
)

// QuotaYieldSnapshotInput is one source-precision snapshot ordered within one cycle and scope.
type QuotaYieldSnapshotInput struct {
	ID               int64
	ObservedAtMS     int64
	Source           string
	RemainingPercent *float64
	UsedPercent      *float64
	BoundaryAccuracy string
	EraIndex         int
}

// QuotaYieldEventInput is one in-cycle, scope-matched monitoring event with matched pricing status.
type QuotaYieldEventInput struct {
	EventID     int64
	TimestampMS int64
	TotalTokens int64
	Failed      bool
	Priced      bool
	CostUSD     float64
}

// QuotaYieldUsageBucket aggregates usage metrics for an attributed interval or partition.
type QuotaYieldUsageBucket struct {
	Requests     int64    `json:"requests"`
	SuccessCalls int64    `json:"success_calls"`
	FailureCalls int64    `json:"failure_calls"`
	TotalTokens  int64    `json:"total_tokens"`
	PricedCalls  int64    `json:"priced_calls"`
	CostUSD      *float64 `json:"cost_usd,omitempty"`
	CostCoverage string   `json:"cost_coverage"`
}

// QuotaYieldSegment represents either a valid quota drop segment or an explicit break segment.
type QuotaYieldSegment struct {
	Index                 int      `json:"index"`
	Kind                  string   `json:"kind"` // single_point | interval_mean | sub_point | break
	BreakReason           string   `json:"break_reason,omitempty"`
	FromMS                int64    `json:"from_ms"`
	ToMS                  int64    `json:"to_ms"`
	Source                string   `json:"source,omitempty"`
	ToSource              string   `json:"to_source,omitempty"`
	StartRemainingPercent *float64 `json:"start_remaining_percent,omitempty"`
	EndRemainingPercent   *float64 `json:"end_remaining_percent,omitempty"`
	DropPP                *float64 `json:"drop_pp,omitempty"`
	SnapshotSamples       int      `json:"snapshot_samples"`
	BoundaryUncertain     bool     `json:"boundary_uncertain"`
	BoundaryEventCount    int      `json:"boundary_event_count,omitempty"`
	QuotaYieldUsageBucket
}

// QuotaHistoryCurvePoint is one point on the cycle remaining-percent chart.
// BreakBefore signals the frontend to break the line before this point.
type QuotaHistoryCurvePoint struct {
	SnapshotID       int64    `json:"snapshot_id"`
	ObservedAtMS     int64    `json:"observed_at_ms"`
	RemainingPercent *float64 `json:"remaining_percent"`
	Source           string   `json:"source"`
	BreakBefore      string   `json:"break_before,omitempty"`
}

// QuotaYieldSummary holds verifiable per-percentage-point yield across valid drop segments.
type QuotaYieldSummary struct {
	Eligible               bool     `json:"eligible"`
	IneligibleReason       string   `json:"ineligible_reason,omitempty"`
	ValidSegmentCount      int      `json:"valid_segment_count"`
	SinglePointSegments    int      `json:"single_point_segments"`
	IntervalMeanSegments   int      `json:"interval_mean_segments"`
	SubPointSegments       int      `json:"sub_point_segments"`
	BreakSegmentCount      int      `json:"break_segment_count"`
	ValidDropPP            float64  `json:"valid_drop_pp"`
	ValidRequests          int64    `json:"valid_requests"`
	ValidTokens            int64    `json:"valid_tokens"`
	ValidPricedCalls       int64    `json:"valid_priced_calls"`
	ValidCostUSD           *float64 `json:"valid_cost_usd,omitempty"`
	TokensPerPP            *float64 `json:"tokens_per_pp,omitempty"`
	RequestsPerPP          *float64 `json:"requests_per_pp,omitempty"`
	CostPerPP              *float64 `json:"cost_per_pp,omitempty"`
	CostCoverage           string   `json:"cost_coverage"`
	BoundaryUncertainCount int      `json:"boundary_uncertain_count"`
	BreakReasons           []string `json:"break_reasons,omitempty"`
}

// QuotaYieldResult is the complete drop-segment and partition output for one cycle.
type QuotaYieldResult struct {
	GapThresholdMS int64                    `json:"gap_threshold_ms"`
	CurvePoints    []QuotaHistoryCurvePoint `json:"curve_points"`
	CurveDownsampled bool                   `json:"curve_downsampled"`
	Segments       []QuotaYieldSegment      `json:"segments"`
	PreBaseline    QuotaYieldUsageBucket    `json:"pre_baseline"`
	PendingTail    QuotaYieldUsageBucket    `json:"pending_tail"`
	CycleObserved  QuotaYieldUsageBucket    `json:"cycle_observed"`
	Yield          QuotaYieldSummary        `json:"yield"`
}

// ResolveQuotaGapThresholdMS computes the conservative observation-gap threshold
// before provider-specific calibration is available.
func ResolveQuotaGapThresholdMS(durationSeconds *int64) int64 {
	if durationSeconds == nil || *durationSeconds <= 0 {
		return defaultRollingGapMS
	}
	quarterMS := (*durationSeconds * 1000) / 4
	if quarterMS < minQuotaGapThresholdMS {
		return minQuotaGapThresholdMS
	}
	if quarterMS > maxQuotaGapThresholdMS {
		return maxQuotaGapThresholdMS
	}
	return quarterMS
}

func effectiveRemainingPercent(s QuotaYieldSnapshotInput) (float64, bool) {
	if s.RemainingPercent != nil && !math.IsNaN(*s.RemainingPercent) && !math.IsInf(*s.RemainingPercent, 0) {
		return *s.RemainingPercent, true
	}
	if s.UsedPercent != nil && !math.IsNaN(*s.UsedPercent) && !math.IsInf(*s.UsedPercent, 0) {
		return 100.0 - *s.UsedPercent, true
	}
	return 0, false
}

func isCycleBoundaryReliable(state, boundaryAccuracy string) bool {
	if strings.EqualFold(strings.TrimSpace(state), "provisional") {
		return false
	}
	acc := strings.ToLower(strings.TrimSpace(boundaryAccuracy))
	return acc == "exact" || acc == "derived"
}

func buildUsageBucket(events []QuotaYieldEventInput) QuotaYieldUsageBucket {
	var requests, successCalls, failureCalls, totalTokens, pricedCalls int64
	var costUSD float64
	for _, ev := range events {
		requests++
		if ev.Failed {
			failureCalls++
		} else {
			successCalls++
		}
		totalTokens += ev.TotalTokens
		if ev.Priced {
			pricedCalls++
			costUSD += ev.CostUSD
		}
	}
	bucket := QuotaYieldUsageBucket{
		Requests:     requests,
		SuccessCalls: successCalls,
		FailureCalls: failureCalls,
		TotalTokens:  totalTokens,
		PricedCalls:  pricedCalls,
	}
	switch {
	case requests == 0:
		bucket.CostCoverage = "empty"
	case pricedCalls == requests:
		c := costUSD
		bucket.CostUSD = &c
		bucket.CostCoverage = "complete"
	case pricedCalls > 0:
		bucket.CostCoverage = "partial"
	default:
		bucket.CostCoverage = "unavailable"
	}
	return bucket
}

// ComputeQuotaCycleYield partitions in-cycle events against ordered source-precision
// snapshots and calculates verifiable per-percentage-point yield.
func ComputeQuotaCycleYield(
	cycleStartMS, cycleEndMS int64,
	cycleState, boundaryAccuracy string,
	durationSeconds *int64,
	rawSnapshots []QuotaYieldSnapshotInput,
	rawEvents []QuotaYieldEventInput,
) QuotaYieldResult {
	gapThresholdMS := ResolveQuotaGapThresholdMS(durationSeconds)
	reliableBoundary := isCycleBoundaryReliable(cycleState, boundaryAccuracy)

	if cycleEndMS <= cycleStartMS {
		return QuotaYieldResult{
			GapThresholdMS: gapThresholdMS,
			CurvePoints:    []QuotaHistoryCurvePoint{},
			Segments:       []QuotaYieldSegment{},
			PreBaseline:    buildUsageBucket(nil),
			PendingTail:    buildUsageBucket(nil),
			CycleObserved:  buildUsageBucket(nil),
			Yield: QuotaYieldSummary{
				Eligible:         false,
				IneligibleReason: "empty_cycle_interval",
				CostCoverage:     "empty",
			},
		}
	}

	// Defensive copy, filter out observations outside [cycleStartMS, cycleEndMS], & stable sort by (observed_at_ms, id).
	snapshots := make([]QuotaYieldSnapshotInput, 0, len(rawSnapshots))
	for _, snap := range rawSnapshots {
		if snap.ObservedAtMS < cycleStartMS || snap.ObservedAtMS > cycleEndMS {
			continue
		}
		snapshots = append(snapshots, snap)
	}
	sort.Slice(snapshots, func(i, j int) bool {
		if snapshots[i].ObservedAtMS != snapshots[j].ObservedAtMS {
			return snapshots[i].ObservedAtMS < snapshots[j].ObservedAtMS
		}
		return snapshots[i].ID < snapshots[j].ID
	})
	// Clip events strictly to cycle [cycleStartMS, cycleEndMS) and sort stably.
	events := make([]QuotaYieldEventInput, 0, len(rawEvents))
	for _, ev := range rawEvents {
		if ev.TimestampMS < cycleStartMS || ev.TimestampMS >= cycleEndMS {
			continue
		}
		events = append(events, ev)
	}
	sort.Slice(events, func(i, j int) bool {
		if events[i].TimestampMS != events[j].TimestampMS {
			return events[i].TimestampMS < events[j].TimestampMS
		}
		return events[i].EventID < events[j].EventID
	})

	// Pre-index event counts by exact millisecond for boundary-uncertainty checks.
	eventCountAtMS := make(map[int64]int, len(events))
	for _, ev := range events {
		eventCountAtMS[ev.TimestampMS]++
	}

	sliceHalfOpen := func(fromMS, toMS int64) []QuotaYieldEventInput {
		if toMS <= fromMS || len(events) == 0 {
			return nil
		}
		// (fromMS, toMS]: first index with TimestampMS > fromMS, end index with TimestampMS > toMS.
		startIdx := sort.Search(len(events), func(i int) bool {
			return events[i].TimestampMS > fromMS
		})
		endIdx := sort.Search(len(events), func(i int) bool {
			return events[i].TimestampMS > toMS
		})
		if startIdx >= endIdx {
			return nil
		}
		return events[startIdx:endIdx]
	}

	sliceUpToInclusive := func(toMS int64) []QuotaYieldEventInput {
		if len(events) == 0 {
			return nil
		}
		endIdx := sort.Search(len(events), func(i int) bool {
			return events[i].TimestampMS > toMS
		})
		if endIdx <= 0 {
			return nil
		}
		return events[:endIdx]
	}

	sliceAfterExclusive := func(fromMS int64) []QuotaYieldEventInput {
		if len(events) == 0 {
			return nil
		}
		startIdx := sort.Search(len(events), func(i int) bool {
			return events[i].TimestampMS > fromMS
		})
		if startIdx >= len(events) {
			return nil
		}
		return events[startIdx:]
	}

	// Any event sharing an exact boundary millisecond with a snapshot has unprovable
	// before/after ordering without stored event-to-snapshot provenance, so mark it
	// boundary-uncertain rather than assuming causal ownership.
	checkBoundaryUncertainty := func(leftSnap, rightSnap QuotaYieldSnapshotInput) (bool, int) {
		count := 0
		if leftCount := eventCountAtMS[leftSnap.ObservedAtMS]; leftCount > 0 {
			count += leftCount
		}
		if rightSnap.ObservedAtMS != leftSnap.ObservedAtMS {
			if rightCount := eventCountAtMS[rightSnap.ObservedAtMS]; rightCount > 0 {
				count += rightCount
			}
		}
		return count > 0, count
	}

	cycleObserved := buildUsageBucket(events)
	result := QuotaYieldResult{
		GapThresholdMS: gapThresholdMS,
		CurvePoints:    []QuotaHistoryCurvePoint{},
		Segments:       []QuotaYieldSegment{},
		CycleObserved:  cycleObserved,
		Yield: QuotaYieldSummary{
			CostCoverage: "empty",
		},
	}

	if len(snapshots) == 0 {
		result.PreBaseline = buildUsageBucket(events)
		result.PendingTail = buildUsageBucket(nil)
		if !reliableBoundary {
			result.Yield.IneligibleReason = "provisional_boundary"
			result.Yield.BreakReasons = []string{"provisional_boundary"}
		} else {
			result.Yield.IneligibleReason = "no_snapshots"
		}
		return result
	}

	// Partition events strictly <= first snapshot timestamp into pre_baseline (never back-projected).
	firstSnapMS := snapshots[0].ObservedAtMS
	result.PreBaseline = buildUsageBucket(sliceUpToInclusive(firstSnapMS))
	lastAttributedEndMS := firstSnapMS

	breakReasonSet := make(map[string]struct{})
	addBreakReason := func(reason string) {
		if reason != "" {
			breakReasonSet[reason] = struct{}{}
		}
	}
	if !reliableBoundary {
		addBreakReason("provisional_boundary")
	}

	// Group consecutive snapshots sharing the exact same ObservedAtMS before admitting
	// any drop so conflicting observations at timestamp T invalidate the entire transition
	// into T instead of committing an earlier drop and silently promoting one row by ID.
	type snapshotGroup struct {
		observedAtMS int64
		rep          QuotaYieldSnapshotInput
		count        int
		hasRem       bool
		rem          float64
		conflict     bool
		missing      bool
	}
	groups := make([]snapshotGroup, 0, len(snapshots))
	for i := 0; i < len(snapshots); {
		ts := snapshots[i].ObservedAtMS
		j := i + 1
		for j < len(snapshots) && snapshots[j].ObservedAtMS == ts {
			j++
		}
		grp := snapshotGroup{
			observedAtMS: ts,
			rep:          snapshots[i],
			count:        j - i,
		}
		var firstRem float64
		firstRemSet := false
		firstSource := strings.TrimSpace(snapshots[i].Source)
		for k := i; k < j; k++ {
			s := snapshots[k]
			remVal, ok := effectiveRemainingPercent(s)
			if !ok {
				grp.missing = true
			} else if !firstRemSet {
				firstRem = remVal
				firstRemSet = true
			} else if math.Abs(remVal-firstRem) > quotaPercentEpsilon {
				grp.conflict = true
			}
			src := strings.TrimSpace(s.Source)
			if firstSource == "" && src != "" {
				firstSource = src
			} else if firstSource != "" && src != "" && !strings.EqualFold(firstSource, src) {
				grp.conflict = true
			}
		}
		if grp.missing && firstRemSet {
			grp.conflict = true
		}
		if !grp.conflict && !grp.missing && firstRemSet {
			grp.hasRem = true
			grp.rem = firstRem
		}
		groups = append(groups, grp)
		i = j
	}

	rawCurve := make([]QuotaHistoryCurvePoint, 0, len(groups))
	segments := make([]QuotaYieldSegment, 0)

	var baseline *QuotaYieldSnapshotInput
	var baselineRem float64
	var prevSnap *QuotaYieldSnapshotInput
	var prevRem float64
	var prevHasRem bool
	flatSamples := 0

	emitBreak := func(reason string, fromSnap, toSnap QuotaYieldSnapshotInput, fromRem, toRem *float64, samples int) {
		addBreakReason(reason)
		segEvents := sliceHalfOpen(lastAttributedEndMS, toSnap.ObservedAtMS)
		if toSnap.ObservedAtMS > lastAttributedEndMS {
			lastAttributedEndMS = toSnap.ObservedAtMS
		}
		uncertain, boundaryCount := checkBoundaryUncertainty(fromSnap, toSnap)
		segments = append(segments, QuotaYieldSegment{
			Index:                 len(segments) + 1,
			Kind:                  "break",
			BreakReason:           reason,
			FromMS:                fromSnap.ObservedAtMS,
			ToMS:                  toSnap.ObservedAtMS,
			Source:                fromSnap.Source,
			ToSource:              toSnap.Source,
			StartRemainingPercent: copyFloatPtr(fromRem),
			EndRemainingPercent:   copyFloatPtr(toRem),
			SnapshotSamples:       samples,
			BoundaryUncertain:     uncertain,
			BoundaryEventCount:    boundaryCount,
			QuotaYieldUsageBucket: buildUsageBucket(segEvents),
		})
	}

	for _, grp := range groups {
		curr := grp.rep
		var currRemPtr *float64
		if grp.hasRem {
			v := grp.rem
			currRemPtr = &v
		}

		point := QuotaHistoryCurvePoint{
			SnapshotID:       curr.ID,
			ObservedAtMS:     curr.ObservedAtMS,
			RemainingPercent: copyFloatPtr(currRemPtr),
			Source:           curr.Source,
		}

		// Conflicting same-timestamp snapshots invalidate the timestamp entirely:
		// never emit a drop into it or promote an arbitrary row ID as the next baseline.
		if grp.conflict {
			point.BreakBefore = "conflict"
			addBreakReason("conflict")
			if baseline != nil {
				bRem := baselineRem
				emitBreak("conflict", *baseline, curr, &bRem, nil, flatSamples+grp.count)
				baseline = nil
				flatSamples = 0
			} else if prevSnap != nil && curr.ObservedAtMS > lastAttributedEndMS {
				emitBreak("conflict", *prevSnap, curr, nil, nil, grp.count)
			}
			rawCurve = append(rawCurve, point)
			cCopy := curr
			prevSnap = &cCopy
			prevHasRem = false
			continue
		}

		if !grp.hasRem {
			point.BreakBefore = "missing_remaining"
			addBreakReason("missing_remaining")
			if baseline != nil {
				bRem := baselineRem
				emitBreak("missing_remaining", *baseline, curr, &bRem, nil, flatSamples+grp.count)
				baseline = nil
				flatSamples = 0
			} else if curr.ObservedAtMS > lastAttributedEndMS {
				prevRef := curr
				if prevSnap != nil {
					prevRef = *prevSnap
				}
				emitBreak("missing_remaining", prevRef, curr, nil, nil, grp.count)
			}
			rawCurve = append(rawCurve, point)
			cCopy := curr
			prevSnap = &cCopy
			prevHasRem = false
			continue
		}

		currRemVal := grp.rem

		// Provisional boundaries cannot establish valid yield segments or continuous drop curves:
		// keep points visibly disconnected and emit provisional_boundary breaks across intervals.
		if !reliableBoundary {
			if prevSnap != nil {
				point.BreakBefore = "provisional_boundary"
				var fromRemPtr *float64
				if prevHasRem {
					r := prevRem
					fromRemPtr = &r
				}
				emitBreak("provisional_boundary", *prevSnap, curr, fromRemPtr, currRemPtr, grp.count+1)
			}
			rawCurve = append(rawCurve, point)
			cCopy := curr
			prevSnap = &cCopy
			prevRem = currRemVal
			prevHasRem = true
			baseline = nil
			flatSamples = 0
			continue
		}

		if baseline == nil {
			if prevSnap != nil {
				if !prevHasRem {
					if len(rawCurve) > 0 && rawCurve[len(rawCurve)-1].BreakBefore == "conflict" {
						point.BreakBefore = "conflict"
					} else {
						point.BreakBefore = "missing_remaining"
					}
				} else if curr.ObservedAtMS-prevSnap.ObservedAtMS > gapThresholdMS {
					point.BreakBefore = "gap_exceeded"
				}
			}
			if curr.ObservedAtMS > lastAttributedEndMS && prevSnap != nil {
				reason := point.BreakBefore
				if reason == "" {
					reason = "missing_remaining"
				}
				emitBreak(reason, *prevSnap, curr, nil, currRemPtr, grp.count)
			}
			rawCurve = append(rawCurve, point)
			cCopy := curr
			baseline = &cCopy
			baselineRem = currRemVal
			prevSnap = &cCopy
			prevRem = currRemVal
			prevHasRem = true
			flatSamples = grp.count
			continue
		}

		// We have both an active baseline and a previous valid snapshot.
		bRem := baselineRem
		eraChanged := curr.EraIndex != prevSnap.EraIndex
		sourceChanged := strings.TrimSpace(curr.Source) != "" &&
			strings.TrimSpace(prevSnap.Source) != "" &&
			!strings.EqualFold(strings.TrimSpace(curr.Source), strings.TrimSpace(prevSnap.Source))
		gapExceeded := curr.ObservedAtMS-prevSnap.ObservedAtMS > gapThresholdMS

		// 1. Disjoint lineage era discontinuity (excluded interval between observations).
		if eraChanged {
			point.BreakBefore = "lineage_gap"
			emitBreak("lineage_gap", *baseline, curr, &bRem, currRemPtr, flatSamples+grp.count)
			rawCurve = append(rawCurve, point)
			cCopy := curr
			baseline = &cCopy
			baselineRem = currRemVal
			prevSnap = &cCopy
			prevRem = currRemVal
			prevHasRem = true
			flatSamples = grp.count
			continue
		}

		// 2. Source discontinuity.
		if sourceChanged {
			point.BreakBefore = "source_discontinuity"
			emitBreak("source_discontinuity", *baseline, curr, &bRem, currRemPtr, flatSamples+grp.count)
			rawCurve = append(rawCurve, point)
			cCopy := curr
			baseline = &cCopy
			baselineRem = currRemVal
			prevSnap = &cCopy
			prevRem = currRemVal
			prevHasRem = true
			flatSamples = grp.count
			continue
		}

		// 3. Observation gap exceeded.
		if gapExceeded {
			point.BreakBefore = "gap_exceeded"
			emitBreak("gap_exceeded", *baseline, curr, &bRem, currRemPtr, flatSamples+grp.count)
			rawCurve = append(rawCurve, point)
			cCopy := curr
			baseline = &cCopy
			baselineRem = currRemVal
			prevSnap = &cCopy
			prevRem = currRemVal
			prevHasRem = true
			flatSamples = grp.count
			continue
		}

		// 3. Reset or rebound (remaining increased).
		if currRemVal > prevRem+quotaPercentEpsilon || currRemVal > baselineRem+quotaPercentEpsilon {
			reason := "rebound"
			if currRemVal >= 99.0-quotaPercentEpsilon && prevRem < 99.0-quotaPercentEpsilon {
				reason = "reset"
			}
			point.BreakBefore = reason
			emitBreak(reason, *baseline, curr, &bRem, currRemPtr, flatSamples+grp.count)
			rawCurve = append(rawCurve, point)
			cCopy := curr
			baseline = &cCopy
			baselineRem = currRemVal
			prevSnap = &cCopy
			prevRem = currRemVal
			prevHasRem = true
			flatSamples = grp.count
			continue
		}

		// 4. Flat hold (remaining unchanged from baseline): accumulate until next drop or pending_tail.
		dropPP := baselineRem - currRemVal
		if dropPP <= quotaPercentEpsilon {
			rawCurve = append(rawCurve, point)
			cCopy := curr
			prevSnap = &cCopy
			prevRem = currRemVal
			prevHasRem = true
			flatSamples += grp.count
			continue
		}

		// 5. Valid drop segment: (baseline.ObservedAtMS, curr.ObservedAtMS].
		segKind := "interval_mean"
		switch {
		case math.Abs(dropPP-1.0) <= quotaSinglePointEpsilon:
			segKind = "single_point"
		case dropPP < 1.0-quotaSinglePointEpsilon:
			segKind = "sub_point"
		}
		segEvents := sliceHalfOpen(lastAttributedEndMS, curr.ObservedAtMS)
		if curr.ObservedAtMS > lastAttributedEndMS {
			lastAttributedEndMS = curr.ObservedAtMS
		}
		uncertain, boundaryCount := checkBoundaryUncertainty(*baseline, curr)
		dropCopy := dropPP
		segments = append(segments, QuotaYieldSegment{
			Index:                 len(segments) + 1,
			Kind:                  segKind,
			FromMS:                baseline.ObservedAtMS,
			ToMS:                  curr.ObservedAtMS,
			Source:                baseline.Source,
			ToSource:              curr.Source,
			StartRemainingPercent: copyFloatPtr(&bRem),
			EndRemainingPercent:   copyFloatPtr(currRemPtr),
			DropPP:                &dropCopy,
			SnapshotSamples:       flatSamples + grp.count,
			BoundaryUncertain:     uncertain,
			BoundaryEventCount:    boundaryCount,
			QuotaYieldUsageBucket: buildUsageBucket(segEvents),
		})

		rawCurve = append(rawCurve, point)
		cCopy := curr
		baseline = &cCopy
		baselineRem = currRemVal
		prevSnap = &cCopy
		prevRem = currRemVal
		prevHasRem = true
		flatSamples = grp.count
	}

	// Trailing un-dropped events after lastAttributedEndMS go to pending_tail.
	result.PendingTail = buildUsageBucket(sliceAfterExclusive(lastAttributedEndMS))
	result.Segments = segments
	result.CurvePoints, result.CurveDownsampled = compressCurvePoints(rawCurve, maxCurveRenderPoints)

	// Aggregate yield strictly across valid drop segments.
	var validDropPP float64
	var validRequests, validTokens, validPricedCalls int64
	var validCostUSD float64
	summary := QuotaYieldSummary{
		CostCoverage: "empty",
	}
	for _, seg := range segments {
		if seg.Kind == "break" {
			summary.BreakSegmentCount++
			continue
		}
		summary.ValidSegmentCount++
		switch seg.Kind {
		case "single_point":
			summary.SinglePointSegments++
		case "interval_mean":
			summary.IntervalMeanSegments++
		case "sub_point":
			summary.SubPointSegments++
		}
		if seg.DropPP != nil {
			validDropPP += *seg.DropPP
		}
		validRequests += seg.Requests
		validTokens += seg.TotalTokens
		validPricedCalls += seg.PricedCalls
		if seg.CostUSD != nil {
			validCostUSD += *seg.CostUSD
		}
		if seg.BoundaryUncertain {
			summary.BoundaryUncertainCount++
		}
	}

	summary.ValidDropPP = validDropPP
	summary.ValidRequests = validRequests
	summary.ValidTokens = validTokens
	summary.ValidPricedCalls = validPricedCalls
	if len(breakReasonSet) > 0 {
		reasons := make([]string, 0, len(breakReasonSet))
		for r := range breakReasonSet {
			reasons = append(reasons, r)
		}
		sort.Strings(reasons)
		summary.BreakReasons = reasons
	}

	switch {
	case validRequests == 0:
		summary.CostCoverage = "empty"
	case validPricedCalls == validRequests:
		c := validCostUSD
		summary.ValidCostUSD = &c
		summary.CostCoverage = "complete"
	case validPricedCalls > 0:
		summary.CostCoverage = "partial"
	default:
		summary.CostCoverage = "unavailable"
	}

	if !reliableBoundary {
		summary.Eligible = false
		summary.IneligibleReason = "provisional_boundary"
	} else if validDropPP <= quotaPercentEpsilon {
		summary.Eligible = false
		summary.IneligibleReason = "no_valid_drops"
	} else {
		summary.Eligible = true
		tpp := float64(validTokens) / validDropPP
		rpp := float64(validRequests) / validDropPP
		summary.TokensPerPP = &tpp
		summary.RequestsPerPP = &rpp
		if summary.CostCoverage == "complete" && summary.ValidCostUSD != nil {
			cpp := *summary.ValidCostUSD / validDropPP
			summary.CostPerPP = &cpp
		}
	}

	result.Yield = summary
	return result
}

func copyFloatPtr(v *float64) *float64 {
	if v == nil {
		return nil
	}
	c := *v
	return &c
}

// compressCurvePoints keeps every first/last/break/value-change/source-change point
// and collapses only interior redundant flat-hold points when a cycle exceeds maxPoints.
func compressCurvePoints(points []QuotaHistoryCurvePoint, maxPoints int) ([]QuotaHistoryCurvePoint, bool) {
	if len(points) <= maxPoints || maxPoints < 4 {
		return points, false
	}
	kept := make([]QuotaHistoryCurvePoint, 0, maxPoints)
	for i, pt := range points {
		if i == 0 || i == len(points)-1 || pt.BreakBefore != "" {
			kept = append(kept, pt)
			continue
		}
		prev := points[i-1]
		next := points[i+1]
		samePrev := sameCurvePointValue(prev, pt) && pt.Source == prev.Source
		sameNext := sameCurvePointValue(pt, next) && pt.Source == next.Source && next.BreakBefore == ""
		if samePrev && sameNext {
			continue
		}
		kept = append(kept, pt)
	}
	if len(kept) <= maxPoints {
		return kept, len(kept) < len(points)
	}
	// If still above budget (e.g. thousands of sub-point ticks), preserve all break points
	// plus uniform stride sampling while retaining first and last points.
	out := make([]QuotaHistoryCurvePoint, 0, maxPoints)
	step := float64(len(kept)-1) / float64(maxPoints-1)
	nextKeep := 0.0
	for i, pt := range kept {
		if i == 0 || i == len(kept)-1 || pt.BreakBefore != "" || float64(i) >= nextKeep-1e-9 {
			out = append(out, pt)
			if float64(i) >= nextKeep-1e-9 {
				nextKeep += step
			}
		}
	}
	return out, true
}

func sameCurvePointValue(a, b QuotaHistoryCurvePoint) bool {
	if a.RemainingPercent == nil && b.RemainingPercent == nil {
		return true
	}
	if a.RemainingPercent == nil || b.RemainingPercent == nil {
		return false
	}
	return math.Abs(*a.RemainingPercent-*b.RemainingPercent) <= quotaPercentEpsilon
}
