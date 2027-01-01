package monitoring

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/usagecube"
	usageeventrepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/usageevent"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/pricing"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/store"
)

const (
	rhythmModeYearGrid       = "year_grid"
	rhythmModeActiveSessions = "active_sessions"

	rhythmHourMS = int64(time.Hour / time.Millisecond)
	// Allow 366 civil days plus a 24h buffer for DST transitions and timezone edges.
	maxRhythmYearSpanMS = int64(367 * 24 * time.Hour / time.Millisecond)
	// Active-session deduplication reads raw usage_events; keep it strictly bounded
	// to operational windows so annual views never trigger a 365-day raw scan.
	maxRhythmActiveSessionsSpanMS = int64(32 * 24 * time.Hour / time.Millisecond)
	rhythmYearReadTimeout         = 30 * time.Second
)

type rhythmSessionEvent struct {
	node      *sessionNode
	timestamp int64
}

type AnalyticsRhythmRequest struct {
	Mode             string   `json:"mode"`
	FromMS           int64    `json:"from_ms"`
	ToMS             int64    `json:"to_ms"`
	Granularity      string   `json:"granularity,omitempty"`
	Timezone         string   `json:"timezone,omitempty"`
	Filters          *Filters `json:"filters,omitempty"`
	SearchQuery      string   `json:"search_query,omitempty"`
	SearchAPIKeyHash string   `json:"search_api_key_hash,omitempty"`
}

type AnalyticsRhythmWindow struct {
	FromMS      int64  `json:"from_ms"`
	ToMS        int64  `json:"to_ms"`
	Granularity string `json:"granularity"`
	Timezone    string `json:"timezone"`
}

type AnalyticsRhythmDayBucket struct {
	DayMS               int64   `json:"day_ms"`
	DateKey             string  `json:"date_key"`
	Calls               int64   `json:"calls"`
	FailedCalls         int64   `json:"failed_calls"`
	TotalTokens         int64   `json:"total_tokens"`
	InputTokens         int64   `json:"input_tokens"`
	OutputTokens        int64   `json:"output_tokens"`
	ReasoningTokens     int64   `json:"reasoning_tokens"`
	CachedTokens        int64   `json:"cached_tokens"`
	CacheReadTokens     int64   `json:"cache_read_tokens"`
	CacheCreationTokens int64   `json:"cache_creation_tokens"`
	CostUSD             float64 `json:"cost_usd"`
	PricedCalls         int64   `json:"priced_calls"`
	LatencySumMS        int64   `json:"latency_sum_ms"`
	LatencySamples      int64   `json:"latency_samples"`
	TTFTSumMS           int64   `json:"ttft_sum_ms"`
	TTFTSamples         int64   `json:"ttft_samples"`
	StreamCalls         int64   `json:"stream_calls"`
	StreamOutputTokens  int64   `json:"stream_output_tokens"`
	StreamDecodeMSSum   int64   `json:"stream_decode_ms_sum"`
}

type AnalyticsRhythmSessionBucket struct {
	BucketMS           int64 `json:"bucket_ms"`
	ActiveSessions     int   `json:"active_sessions"`
	AttributedRequests int64 `json:"attributed_requests"`
}

type AnalyticsRhythmSessionCoverage struct {
	RetainedRequests       int64  `json:"retained_requests"`
	AttributedRequests     int64  `json:"attributed_requests"`
	UnattributedRequests   int64  `json:"unattributed_requests"`
	IsTruncatedByRetention bool   `json:"is_truncated_by_retention"`
	IsIncomplete           bool   `json:"is_incomplete"`
	RetentionStartMS       *int64 `json:"retention_start_ms,omitempty"`
}

type AnalyticsRhythmResponse struct {
	Mode                  string                          `json:"mode"`
	GeneratedAtMS         int64                           `json:"generated_at_ms"`
	Window                AnalyticsRhythmWindow           `json:"window"`
	FirstStoredMS         *int64                          `json:"first_stored_ms,omitempty"`
	CoverageStartMS       *int64                          `json:"coverage_start_ms,omitempty"`
	PreCubeDeletedHistory bool                            `json:"pre_cube_deleted_history,omitempty"`
	Pricing               *AnalyticsCubePricing           `json:"pricing,omitempty"`
	DegradedReason        string                          `json:"degraded_reason,omitempty"`
	UnsupportedFilters    []string                        `json:"unsupported_filters,omitempty"`
	Days                  []AnalyticsRhythmDayBucket      `json:"days,omitempty"`
	SessionBuckets        []AnalyticsRhythmSessionBucket  `json:"session_buckets,omitempty"`
	SessionCoverage       *AnalyticsRhythmSessionCoverage `json:"session_coverage,omitempty"`
}

func (s *Service) AnalyticsRhythm(ctx context.Context, req AnalyticsRhythmRequest) (*AnalyticsRhythmResponse, error) {
	mode := strings.TrimSpace(req.Mode)
	if req.FromMS <= 0 || req.ToMS <= req.FromMS || req.ToMS-req.FromMS > maxRhythmYearSpanMS {
		return nil, ErrSessionRequest
	}
	tzName, loc := resolveCubeLocation(req.Timezone)
	switch mode {
	case rhythmModeYearGrid:
		return s.analyticsRhythmYearGrid(ctx, req, tzName, loc)
	case rhythmModeActiveSessions:
		return s.analyticsRhythmActiveSessions(ctx, req, tzName, loc)
	default:
		return nil, ErrSessionRequest
	}
}

func collectRhythmYearUnsupportedFilters(filter store.AnalyticsFilter) []string {
	var unsupported []string
	if strings.TrimSpace(filter.SearchQuery) != "" || strings.TrimSpace(filter.SearchAPIKeyHash) != "" {
		unsupported = append(unsupported, "search_query")
	}
	if hasNonEmptyString(filter.ClientCategories) {
		unsupported = append(unsupported, "client_categories")
	}
	if filter.MinLatencyMS > 0 {
		unsupported = append(unsupported, "min_latency_ms")
	}
	if strings.TrimSpace(filter.CacheStatus) != "" {
		unsupported = append(unsupported, "cache_status")
	}
	if len(filter.CredentialScopes) > 0 ||
		hasNonEmptyString(filter.Accounts) ||
		hasNonEmptyString(filter.CredentialIDs) ||
		hasNonEmptyString(filter.AuthIndices) ||
		hasNonEmptyString(filter.SourceHashes) ||
		hasNonEmptyString(filter.ProjectIDs) {
		unsupported = append(unsupported, "credential_scope")
	}
	if hasNonEmptyString(filter.FailCodes) ||
		hasNonEmptyString(filter.RequestTypes) ||
		hasNonEmptyString(filter.HeaderErrorKinds) ||
		hasNonEmptyString(filter.HeaderErrorCodes) ||
		hasNonEmptyString(filter.HeaderQuotaPlans) ||
		hasNonEmptyString(filter.HeaderTraceIDs) {
		unsupported = append(unsupported, "advanced_event_filters")
	}
	return unsupported
}

func rhythmYearTimezoneHasSubHourOffset(loc *time.Location, fromMS, toMS int64) bool {
	if loc == nil {
		return false
	}
	const stepMS = int64(7 * 24 * time.Hour / time.Millisecond)
	for ts := fromMS; ts < toMS; ts += stepMS {
		if _, offset := time.UnixMilli(ts).In(loc).Zone(); offset%3600 != 0 {
			return true
		}
		if toMS-ts <= stepMS {
			break
		}
	}
	_, offset := time.UnixMilli(toMS).In(loc).Zone()
	return offset%3600 != 0
}

func (s *Service) analyticsRhythmYearGrid(
	ctx context.Context,
	req AnalyticsRhythmRequest,
	tzName string,
	loc *time.Location,
) (*AnalyticsRhythmResponse, error) {
	queryCtx, cancel := context.WithTimeout(ctx, rhythmYearReadTimeout)
	defer cancel()
	readError := func(err error) error {
		if ctxErr := queryCtx.Err(); ctxErr != nil {
			return ctxErr
		}
		return err
	}

	nowMS := time.Now().UnixMilli()
	window := AnalyticsRhythmWindow{
		FromMS:      req.FromMS,
		ToMS:        req.ToMS,
		Granularity: cubeGranularityDay,
		Timezone:    tzName,
	}
	if rhythmYearTimezoneHasSubHourOffset(loc, req.FromMS, req.ToMS) {
		tx, err := s.store.SQLDB().BeginTx(queryCtx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return nil, readError(err)
		}
		firstStoredMS, firstErr := earliestAggregateTimestampMSTx(queryCtx, tx)
		_ = tx.Rollback()
		if firstErr != nil {
			return nil, readError(firstErr)
		}
		return &AnalyticsRhythmResponse{
			Mode:           rhythmModeYearGrid,
			GeneratedAtMS:  nowMS,
			Window:         window,
			FirstStoredMS:  firstStoredMS,
			DegradedReason: "unsupported_timezone_offset",
			Days:           []AnalyticsRhythmDayBucket{},
		}, nil
	}
	if req.FromMS%rhythmHourMS != 0 || req.ToMS%rhythmHourMS != 0 {
		return nil, ErrSessionRequest
	}
	filters := Filters{}
	if req.Filters != nil {
		filters = *req.Filters
	}
	rawFilter := buildFilter(Request{
		FromMS:           req.FromMS,
		ToMS:             req.ToMS,
		SearchQuery:      req.SearchQuery,
		SearchAPIKeyHash: req.SearchAPIKeyHash,
		Filters:          filters,
	})
	unsupported := collectRhythmYearUnsupportedFilters(rawFilter)
	if len(unsupported) > 0 {
		tx, err := s.store.SQLDB().BeginTx(queryCtx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return nil, readError(err)
		}
		firstStoredMS, firstErr := earliestAggregateTimestampMSTx(queryCtx, tx)
		_ = tx.Rollback()
		if firstErr != nil {
			return nil, readError(firstErr)
		}
		return &AnalyticsRhythmResponse{
			Mode:               rhythmModeYearGrid,
			GeneratedAtMS:      nowMS,
			Window:             window,
			FirstStoredMS:      firstStoredMS,
			DegradedReason:     "unsupported_event_filters",
			UnsupportedFilters: unsupported,
			Days:               []AnalyticsRhythmDayBucket{},
		}, nil
	}
	tx, err := s.store.SQLDB().BeginTx(queryCtx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, readError(err)
	}
	defer func() { _ = tx.Rollback() }()

	firstStoredMS, err := earliestAggregateTimestampMSTx(queryCtx, tx)
	if err != nil {
		return nil, readError(err)
	}
	prices, err := s.store.ModelPrices.LoadAllTx(queryCtx, tx)
	if err != nil && !errors.Is(err, store.ErrUsagePricingCoverageIncomplete) {
		return nil, readError(err)
	}
	pricingUnavailable := errors.Is(err, store.ErrUsagePricingCoverageIncomplete)

	cubeReq := AnalyticsCubeRequest{
		FromMS:  req.FromMS,
		ToMS:    req.ToMS,
		Filters: filters,
	}
	cubeFilter := buildUsageCubeFilter(cubeReq, req.FromMS, req.ToMS)
	dayMap := make(map[string]*AnalyticsRhythmDayBucket, 366)
	var totalRequests, pricedRequests int64
	var lastBucketMS int64
	var lastAcc *AnalyticsRhythmDayBucket

	cov, err := s.store.UsageCube.StreamSummaryTx(queryCtx, tx, cubeFilter, func(row usagecube.Row) error {
		if err := queryCtx.Err(); err != nil {
			return err
		}
		if lastAcc == nil || row.BucketMS != lastBucketMS {
			local := time.UnixMilli(row.BucketMS).In(loc)
			dateKey := local.Format("2006-01-02")
			lastAcc = dayMap[dateKey]
			if lastAcc == nil {
				lastAcc = &AnalyticsRhythmDayBucket{
					DayMS:   rhythmCivilDayStartMS(local.Year(), local.Month(), local.Day(), loc),
					DateKey: dateKey,
				}
				dayMap[dateKey] = lastAcc
			}
			lastBucketMS = row.BucketMS
		}
		acc := lastAcc
		var costUSD float64
		var pricedCalls int64
		if !pricingUnavailable {
			models := [2]string{row.BillingModel, row.AnalyticsModel}
			tokens := pricing.ModelTokens{
				PricingModel:            row.PricingModel,
				ContextThresholdTokens:  row.ContextThresholdTokens,
				InputTokens:             row.NormalizedTotalInputTokens,
				OutputTokens:            row.OutputTokens,
				ReasoningTokens:         row.ReasoningTokens,
				CachedTokens:            row.CachedTokens,
				CacheReadTokens:         row.CacheReadTokens,
				CacheCreationTokens:     row.CacheCreationTokens,
				LongInputTokens:         row.LongInputTokens,
				LongOutputTokens:        row.LongOutputTokens,
				LongCachedTokens:        row.LongCachedTokens,
				LongCacheReadTokens:     row.LongCacheReadTokens,
				LongCacheCreationTokens: row.LongCacheCreationTokens,
			}
			if cost, matched := pricing.CostForModelCandidatesWithServiceTierMatched(models[:], row.ServiceTier, tokens, prices); matched {
				costUSD = cost
				pricedCalls = row.Calls
			}
		}
		acc.Calls += row.Calls
		if row.Failed {
			acc.FailedCalls += row.Calls
		}
		acc.TotalTokens += row.TotalTokens
		acc.InputTokens += row.InputTokens
		acc.OutputTokens += row.OutputTokens
		acc.ReasoningTokens += row.ReasoningTokens
		acc.CachedTokens += row.CachedTokens
		acc.CacheReadTokens += row.NormalizedCacheReadTokens
		acc.CacheCreationTokens += row.NormalizedCacheCreationTokens
		acc.CostUSD += costUSD
		acc.PricedCalls += pricedCalls
		acc.LatencySumMS += row.LatencySumMS
		acc.LatencySamples += row.LatencySamples
		acc.TTFTSumMS += row.TTFTSumMS
		acc.TTFTSamples += row.TTFTSamples
		acc.StreamCalls += row.StreamCalls
		acc.StreamOutputTokens += row.StreamOutputTokens + row.StreamReasoningTokens
		acc.StreamDecodeMSSum += row.StreamDecodeMSSum
		totalRequests += row.Calls
		pricedRequests += pricedCalls
		return nil
	})
	if err != nil {
		return nil, readError(err)
	}
	if err := tx.Commit(); err != nil {
		return nil, readError(err)
	}

	var coverageStartMS *int64
	if cov.MinBucketMS.Valid && cov.MinBucketMS.Int64 > 0 {
		minMS := cov.MinBucketMS.Int64
		coverageStartMS = &minMS
	} else {
		coverageStartMS = cloneSessionPointer(firstStoredMS)
	}
	pricingInfo := buildCubePricingInfo(totalRequests, pricedRequests, cov.HistoricalBandingPartial, pricingUnavailable)
	if !cov.Ready {
		return &AnalyticsRhythmResponse{
			Mode:                  rhythmModeYearGrid,
			GeneratedAtMS:         nowMS,
			Window:                window,
			FirstStoredMS:         firstStoredMS,
			CoverageStartMS:       coverageStartMS,
			PreCubeDeletedHistory: cov.PreCubeDeletedHistory,
			Pricing:               &pricingInfo,
			DegradedReason:        "cube_not_ready",
			Days:                  []AnalyticsRhythmDayBucket{},
		}, nil
	}

	days := make([]AnalyticsRhythmDayBucket, 0, len(dayMap))
	for _, acc := range dayMap {
		days = append(days, *acc)
	}
	slices.SortFunc(days, func(a, b AnalyticsRhythmDayBucket) int {
		return cmp.Compare(a.DayMS, b.DayMS)
	})
	return &AnalyticsRhythmResponse{
		Mode:                  rhythmModeYearGrid,
		GeneratedAtMS:         nowMS,
		Window:                window,
		FirstStoredMS:         firstStoredMS,
		CoverageStartMS:       coverageStartMS,
		PreCubeDeletedHistory: cov.PreCubeDeletedHistory,
		Pricing:               &pricingInfo,
		Days:                  days,
	}, nil
}

// earliestAggregateTimestampMSTx reads only pre-aggregated rollup tables
// (never scanning raw usage_events, even when timestamp indexes are deferred).
func earliestAggregateTimestampMSTx(ctx context.Context, tx *sql.Tx) (*int64, error) {
	var cubeMin, hourMin sql.NullInt64
	if err := tx.QueryRowContext(
		ctx,
		`select min(bucket_ms) from usage_analytics_hourly_cube_v1
			where structure_revision = (
				select structure_revision from usage_analytics_cube_state
				where rollup_name = ? and structure_revision != '' and status not in ('clearing', 'rebuilding')
			)`,
		usagecube.RollupName,
	).Scan(&cubeMin); err != nil {
		return nil, err
	}
	if err := tx.QueryRowContext(
		ctx,
		`select min(bucket_ms) from usage_hourly_aggregate_v1
			where exists (
				select 1 from usage_hourly_aggregate_state
				where aggregate_name = 'hourly_core' and status not in ('clearing', 'rebuilding')
			)`,
	).Scan(&hourMin); err != nil {
		return nil, err
	}
	var earliest int64
	found := false
	for _, candidate := range []sql.NullInt64{cubeMin, hourMin} {
		if !candidate.Valid || candidate.Int64 <= 0 {
			continue
		}
		if !found || candidate.Int64 < earliest {
			earliest = candidate.Int64
			found = true
		}
	}
	if !found {
		return nil, nil
	}
	return &earliest, nil
}

// rhythmCivilDayStartMS returns the earliest valid UTC millisecond belonging to
// civil date (year, month, day) in loc, handling both midnight DST spring-forward
// gaps (e.g. America/Santiago 00:00 -> 01:00) and midnight DST fall-back repeats.
func rhythmCivilDayStartMS(year int, month time.Month, day int, loc *time.Location) int64 {
	if loc == nil {
		loc = time.UTC
	}
	t := time.Date(year, month, day, 0, 0, 0, 0, loc)
	if t.Year() == year && t.Month() == month && t.Day() == day {
		if earlier := t.Add(-time.Hour); earlier.Year() == year && earlier.Month() == month && earlier.Day() == day {
			return earlier.UnixMilli()
		}
		return t.UnixMilli()
	}
	for h := 1; h <= 4; h++ {
		cand := time.Date(year, month, day, h, 0, 0, 0, loc)
		if cand.Year() == year && cand.Month() == month && cand.Day() == day {
			return cand.UnixMilli()
		}
	}
	return t.UnixMilli()
}

func normalizeRhythmSessionGranularity(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", cubeGranularityHour:
		return cubeGranularityHour, true
	case cubeGranularityDay:
		return cubeGranularityDay, true
	default:
		return "", false
	}
}

func (s *Service) analyticsRhythmActiveSessions(
	ctx context.Context,
	req AnalyticsRhythmRequest,
	tzName string,
	loc *time.Location,
) (*AnalyticsRhythmResponse, error) {
	granularity, ok := normalizeRhythmSessionGranularity(req.Granularity)
	if !ok {
		return nil, ErrSessionRequest
	}
	if req.ToMS-req.FromMS > maxRhythmActiveSessionsSpanMS {
		return nil, ErrSessionQueryBudget
	}
	select {
	case sessionBuildSlots <- struct{}{}:
		defer func() { <-sessionBuildSlots }()
	default:
		return nil, ErrSessionQueryBudget
	}
	queryCtx, cancel := context.WithTimeout(ctx, sessionReadTimeout)
	defer cancel()
	filterReq := Request{
		FromMS:           req.FromMS,
		ToMS:             req.ToMS,
		SearchQuery:      req.SearchQuery,
		SearchAPIKeyHash: req.SearchAPIKeyHash,
	}
	if req.Filters != nil {
		filterReq.Filters = *req.Filters
	}
	baseFilter := buildFilter(filterReq)
	if !sessionLineageWithinBudget(baseFilter) {
		return nil, ErrSessionQueryBudget
	}
	filter, _, err := s.buildAnalyticsFilter(queryCtx, baseFilter)
	if err != nil {
		return nil, mapRhythmSessionError(ctx, queryCtx, err)
	}

	tx, err := s.store.SQLDB().BeginTx(queryCtx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, mapRhythmSessionError(ctx, queryCtx, err)
	}
	defer func() { _ = tx.Rollback() }()

	watermark, err := usageeventrepo.SessionEventWatermarkTx(queryCtx, tx)
	if err != nil {
		return nil, mapRhythmSessionError(ctx, queryCtx, err)
	}
	rawCoverage, err := s.store.UsageArchives.RawCoverageBoundsTx(queryCtx, tx, req.FromMS, req.ToMS)
	if err != nil {
		return nil, mapRhythmSessionError(ctx, queryCtx, err)
	}
	retentionStartMS, err := earliestRawUsageEventTimestampMSTx(queryCtx, tx, watermark)
	if err != nil {
		return nil, mapRhythmSessionError(ctx, queryCtx, err)
	}

	graph := sessionGraph{nodes: make(map[usageeventrepo.SessionIdentity]*sessionNode)}
	evidence := make([]rhythmSessionEvent, 0, 256)
	var retainedRequests, unattributedRequests int64
	if err := usageeventrepo.StreamSessionEventsTx(queryCtx, tx, filter, watermark, func(event usageeventrepo.SessionEvent) error {
		retainedRequests++
		if event.Identity == (usageeventrepo.SessionIdentity{}) {
			unattributedRequests++
			return nil
		}
		node, nodeErr := graph.node(event.Identity)
		if nodeErr != nil {
			return nodeErr
		}
		evidence = append(evidence, rhythmSessionEvent{timestamp: event.TimestampMS, node: node})
		return nil
	}); err != nil {
		return nil, mapRhythmSessionError(ctx, queryCtx, err)
	}
	seeds := make([]usageeventrepo.SessionIdentity, 0, len(graph.nodes))
	for id := range graph.nodes {
		seeds = append(seeds, id)
	}
	if err := usageeventrepo.StreamSessionAncestorEdgesTx(queryCtx, tx, watermark, seeds, graph.add); err != nil {
		return nil, mapRhythmSessionError(ctx, queryCtx, err)
	}
	if err := tx.Commit(); err != nil {
		return nil, mapRhythmSessionError(ctx, queryCtx, err)
	}

	if _, err := graph.resolve(queryCtx, len(seeds), func(i int) *sessionNode {
		return graph.nodes[seeds[i]]
	}); err != nil {
		return nil, mapRhythmSessionError(ctx, queryCtx, err)
	}

	type bucketAcc struct {
		roots              map[usageeventrepo.SessionIdentity]struct{}
		attributedRequests int64
	}
	bucketsMap := make(map[int64]*bucketAcc)
	var attributedRequests int64
	for _, ev := range evidence {
		if err := queryCtx.Err(); err != nil {
			return nil, mapRhythmSessionError(ctx, queryCtx, err)
		}
		if ev.node == nil || ev.node.root == nil {
			unattributedRequests++
			continue
		}
		attributedRequests++
		bucketMS := cubeBucketMS(ev.timestamp, granularity, loc)
		acc := bucketsMap[bucketMS]
		if acc == nil {
			acc = &bucketAcc{roots: make(map[usageeventrepo.SessionIdentity]struct{})}
			bucketsMap[bucketMS] = acc
		}
		acc.roots[ev.node.root.identity] = struct{}{}
		acc.attributedRequests++
	}

	buckets := make([]AnalyticsRhythmSessionBucket, 0, len(bucketsMap))
	for bucketMS, acc := range bucketsMap {
		buckets = append(buckets, AnalyticsRhythmSessionBucket{
			BucketMS:           bucketMS,
			ActiveSessions:     len(acc.roots),
			AttributedRequests: acc.attributedRequests,
		})
	}
	slices.SortFunc(buckets, func(a, b AnalyticsRhythmSessionBucket) int {
		return cmp.Compare(a.BucketMS, b.BucketMS)
	})

	return &AnalyticsRhythmResponse{
		Mode:          rhythmModeActiveSessions,
		GeneratedAtMS: time.Now().UnixMilli(),
		Window: AnalyticsRhythmWindow{
			FromMS:      req.FromMS,
			ToMS:        req.ToMS,
			Granularity: granularity,
			Timezone:    tzName,
		},
		FirstStoredMS:  cloneSessionPointer(retentionStartMS),
		SessionBuckets: buckets,
		SessionCoverage: &AnalyticsRhythmSessionCoverage{
			RetainedRequests:       retainedRequests,
			AttributedRequests:     attributedRequests,
			UnattributedRequests:   unattributedRequests,
			IsTruncatedByRetention: rawCoverage.RawDeletedEventCount > 0,
			IsIncomplete:           rawCoverage.Incomplete,
			RetentionStartMS:       cloneSessionPointer(retentionStartMS),
		},
	}, nil
}

func mapRhythmSessionError(parentCtx, queryCtx context.Context, err error) error {
	if errors.Is(err, usageeventrepo.ErrSessionAncestorIndexUnavailable) {
		return ErrSessionPreparing
	}
	if errors.Is(err, usageeventrepo.ErrSessionScanBudget) || (parentCtx.Err() == nil && errors.Is(queryCtx.Err(), context.DeadlineExceeded)) {
		return ErrSessionQueryBudget
	}
	return err
}
