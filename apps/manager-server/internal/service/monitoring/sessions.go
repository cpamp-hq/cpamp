package monitoring

import (
	"context"
	"database/sql"
	"errors"
	"time"

	usageeventrepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/usageevent"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/store"
)

const (
	defaultSessionPage     = 25
	maxSessionPage         = 100
	sessionReadTimeout     = 20 * time.Second
	maxSessionWindowSpanMS = int64(366 * 24 * time.Hour / time.Millisecond)
)

var (
	ErrSessionQueryBudget = errors.New("session analytics exceeds work limits; narrow the time range or filters and try again")
	ErrSessionPreparing   = errors.New("session analytics is waiting for its historical lookup index")
	ErrSessionExpired     = errors.New("the session snapshot has expired; refresh the Sessions list")
	ErrSessionRequest     = errors.New("invalid session analytics request")
)

// Pointer fields distinguish a continuation from a new snapshot query. Page
// and SelectedKey apply only to new snapshots; page size is fixed per snapshot.
type AnalyticsSessionsRequest struct {
	FromMS           *int64   `json:"from_ms"`
	ToMS             *int64   `json:"to_ms"`
	Timezone         *string  `json:"timezone"`
	Filters          *Filters `json:"filters"`
	SearchQuery      *string  `json:"search_query"`
	SearchAPIKeyHash *string  `json:"search_api_key_hash"`
	Sort             *string  `json:"sort"`
	Cursor           *string  `json:"cursor"`
	Limit            *int     `json:"limit"`
	Page             *int     `json:"page"`
	SelectedKey      *string  `json:"selected_key"`
}

type AnalyticsSessionDetailRequest struct {
	SessionRef string  `json:"session_ref"`
	Section    string  `json:"section"`
	ScopeMode  string  `json:"scope_mode,omitempty"`
	Cursor     *string `json:"cursor"`
	Limit      *int    `json:"limit"`
}
type SessionMetrics struct {
	Requests       int64    `json:"requests"`
	FailedRequests int64    `json:"failed_requests"`
	TotalTokens    int64    `json:"total_tokens"`
	CostUSD        *float64 `json:"cost_usd"`
	PricedRequests int64    `json:"priced_requests"`
	CacheHitRate   *float64 `json:"cache_hit_rate"`
}

type AnalyticsSessionWindow struct {
	FromMS int64 `json:"from_ms"`
	ToMS   int64 `json:"to_ms"`
}

type AnalyticsSessionCoverage struct {
	RetainedRequests       int64  `json:"retained_requests"`
	AttributedRequests     int64  `json:"attributed_requests"`
	IsTruncatedByRetention bool   `json:"is_truncated_by_retention"`
	IsIncomplete           bool   `json:"is_incomplete"`
	RetentionStartMS       *int64 `json:"retention_start_ms,omitempty"`
}
type AnalyticsSessionSummary struct {
	ActiveRoots          int              `json:"active_roots"`
	UnattributedRequests int64            `json:"unattributed_requests"`
	RootMetrics          SessionMetrics   `json:"root_metrics"`
	ChildMetrics         SessionMetrics   `json:"child_metrics"`
	Anomalies            map[string]int64 `json:"anomalies"`
}

type AnalyticsSessionRow struct {
	Ref              string         `json:"ref"`
	ReconcileKey     string         `json:"reconcile_key"`
	Label            string         `json:"label"`
	FirstMS          int64          `json:"first_ms"`
	LastMS           int64          `json:"last_ms"`
	ChildCount       int            `json:"child_count"`
	ClientCategories []string       `json:"client_categories"`
	Models           []string       `json:"models"`
	Own              SessionMetrics `json:"own"`
	Inclusive        SessionMetrics `json:"inclusive"`
	Anomalies        []string       `json:"anomalies"`
}

type AnalyticsSessionsResponse struct {
	GeneratedAtMS   int64                    `json:"generated_at_ms"`
	Window          AnalyticsSessionWindow   `json:"window"`
	Coverage        AnalyticsSessionCoverage `json:"coverage"`
	Summary         AnalyticsSessionSummary  `json:"summary"`
	Total           int                      `json:"total"`
	Page            int                      `json:"page"`
	Rows            []AnalyticsSessionRow    `json:"rows"`
	NextCursor      *string                  `json:"next_cursor"`
	PreviousCursor  *string                  `json:"previous_cursor"`
	SelectedSession *AnalyticsSessionRow     `json:"selected_session"`
}

type AnalyticsSessionNode struct {
	Ref       string         `json:"ref"`
	ParentRef *string        `json:"parent_ref"`
	Label     string         `json:"label"`
	Depth     int            `json:"depth"`
	Own       SessionMetrics `json:"own"`
	Inclusive SessionMetrics `json:"inclusive"`
	Anomalies []string       `json:"anomalies"`
}

type AnalyticsSessionTimelineRow struct {
	FromMS  int64          `json:"from_ms"`
	ToMS    int64          `json:"to_ms"`
	Metrics SessionMetrics `json:"metrics"`
}

type AnalyticsSessionCompositionRow struct {
	Dimension    string         `json:"dimension"`
	Label        string         `json:"label"`
	Provider     string         `json:"provider,omitempty"`
	CredentialID string         `json:"credential_id,omitempty"`
	AuthFile     string         `json:"auth_file,omitempty"`
	AuthIndex    string         `json:"auth_index,omitempty"`
	AuthLabel    string         `json:"auth_label,omitempty"`
	Account      string         `json:"account,omitempty"`
	Metrics      SessionMetrics `json:"metrics"`
}

type AnalyticsSessionRequestRow struct {
	Ref          string   `json:"ref"`
	TimestampMS  int64    `json:"timestamp_ms"`
	Model        string   `json:"model"`
	Provider     string   `json:"provider"`
	NodeRef      string   `json:"node_ref,omitempty"`
	NodeLabel    string   `json:"node_label,omitempty"`
	IsRoot       bool     `json:"is_root"`
	Failed       bool     `json:"failed"`
	TotalTokens  int64    `json:"total_tokens"`
	CostUSD      *float64 `json:"cost_usd"`
	CacheHitRate *float64 `json:"cache_hit_rate"`
}

type AnalyticsSessionDetailResponse struct {
	Session          AnalyticsSessionRow              `json:"session"`
	Section          string                           `json:"section"`
	ScopeMode        string                           `json:"scope_mode"`
	Window           *AnalyticsSessionWindow          `json:"window,omitempty"`
	Coverage         *AnalyticsSessionCoverage        `json:"coverage,omitempty"`
	Total            int                              `json:"total"`
	Nodes            []AnalyticsSessionNode           `json:"nodes"`
	Timeline         []AnalyticsSessionTimelineRow    `json:"timeline"`
	TimelineBucketMS *int64                           `json:"timeline_bucket_ms,omitempty"` // zero denotes a civil day
	Composition      []AnalyticsSessionCompositionRow `json:"composition"`
	Requests         []AnalyticsSessionRequestRow     `json:"requests"`
	NextCursor       *string                          `json:"next_cursor"`
}

func sessionPageLimit(limit *int) (int, error) {
	if limit == nil {
		return defaultSessionPage, nil
	}
	if *limit < 1 || *limit > maxSessionPage {
		return 0, ErrSessionRequest
	}
	return *limit, nil
}

func sessionSupportedSort(sort string) bool {
	return sort == "recent" || sort == "cost" || sort == "requests"
}

func (s *Service) AnalyticsSessions(ctx context.Context, req AnalyticsSessionsRequest) (*AnalyticsSessionsResponse, error) {
	limit, err := sessionPageLimit(req.Limit)
	if err != nil {
		return nil, err
	}
	if req.Cursor != nil {
		if *req.Cursor == "" || req.FromMS != nil || req.ToMS != nil || req.Sort != nil || req.Timezone != nil || req.Filters != nil || req.SearchQuery != nil || req.SearchAPIKeyHash != nil || req.Page != nil || req.SelectedKey != nil {
			return nil, ErrSessionRequest
		}
		return sessionSnapshots.listPage(s, *req.Cursor, req.Limit)
	}
	if req.FromMS == nil || req.ToMS == nil || *req.FromMS <= 0 || *req.FromMS >= *req.ToMS {
		return nil, ErrSessionRequest
	}
	if *req.ToMS-*req.FromMS > maxSessionWindowSpanMS {
		return nil, ErrSessionRequest
	}
	page := 1
	if req.Page != nil {
		page = *req.Page
		if page < 1 {
			return nil, ErrSessionRequest
		}
	}
	sort := "recent"
	if req.Sort != nil {
		sort = *req.Sort
	}
	if !sessionSupportedSort(sort) {
		return nil, ErrSessionRequest
	}

	// Fail fast instead of queuing transactions behind abandoned or concurrent
	// requests. The cache and this admission gate are process-global.
	select {
	case sessionBuildSlots <- struct{}{}:
		defer func() { <-sessionBuildSlots }()
	default:
		return nil, ErrSessionQueryBudget
	}
	queryCtx, cancel := context.WithTimeout(ctx, sessionReadTimeout)
	defer cancel()
	snapshot, err := s.buildSessionSnapshot(queryCtx, req, sort)
	if err != nil {
		if errors.Is(err, usageeventrepo.ErrSessionAncestorIndexUnavailable) {
			return nil, ErrSessionPreparing
		}
		if errors.Is(err, usageeventrepo.ErrSessionScanBudget) || (ctx.Err() == nil && errors.Is(queryCtx.Err(), context.DeadlineExceeded)) {
			return nil, ErrSessionQueryBudget
		}
		return nil, err
	}
	if err := queryCtx.Err(); err != nil {
		if ctx.Err() == nil {
			return nil, ErrSessionQueryBudget
		}
		return nil, err
	}
	return sessionSnapshots.publish(s, snapshot, limit, page, req.SelectedKey)
}

func normalizeSessionDetailScopeMode(raw string) (string, bool) {
	switch raw {
	case "", sessionScopeWindow:
		return sessionScopeWindow, true
	case sessionScopeFullRetention:
		return sessionScopeFullRetention, true
	default:
		return "", false
	}
}

func (s *Service) AnalyticsSessionDetail(ctx context.Context, req AnalyticsSessionDetailRequest) (*AnalyticsSessionDetailResponse, error) {
	limit, err := sessionPageLimit(req.Limit)
	if err != nil || req.SessionRef == "" || (req.Cursor != nil && *req.Cursor == "") {
		return nil, ErrSessionRequest
	}
	scopeMode, ok := normalizeSessionDetailScopeMode(req.ScopeMode)
	if !ok {
		return nil, ErrSessionRequest
	}
	switch req.Section {
	case sessionSectionTree, sessionSectionTimeline, sessionSectionComposition, sessionSectionRequests:
	default:
		return nil, ErrSessionRequest
	}
	if scopeMode == sessionScopeWindow {
		return sessionSnapshots.detailPage(s, req, sessionScopeWindow, limit)
	}
	lookup, cached, err := sessionSnapshots.lookupFull(s, req)
	if err != nil {
		return nil, err
	}
	if cached {
		genCtx, genCancel := context.WithTimeout(ctx, sessionReadTimeout)
		currentGen, genErr := s.readSessionGenerationDB(genCtx)
		genCancel()
		if genErr != nil {
			if ctx.Err() == nil && errors.Is(genCtx.Err(), context.DeadlineExceeded) {
				return nil, ErrSessionQueryBudget
			}
			return nil, genErr
		}
		if currentGen != lookup.generation {
			sessionSnapshots.evictSnapshot(s, lookup.snapshotID)
			return nil, ErrSessionExpired
		}
		return sessionSnapshots.cachedFullPage(s, req, lookup.rootIndex, limit)
	}
	select {
	case sessionBuildSlots <- struct{}{}:
		defer func() { <-sessionBuildSlots }()
	default:
		return nil, ErrSessionQueryBudget
	}
	queryCtx, cancel := context.WithTimeout(ctx, sessionReadTimeout)
	defer cancel()
	entry, err := s.buildFullRetentionRootEntry(queryCtx, lookup)
	if err != nil {
		if errors.Is(err, ErrSessionExpired) {
			sessionSnapshots.evictSnapshot(s, lookup.snapshotID)
			return nil, ErrSessionExpired
		}
		if errors.Is(err, usageeventrepo.ErrSessionAncestorIndexUnavailable) {
			return nil, ErrSessionPreparing
		}
		if errors.Is(err, usageeventrepo.ErrSessionScanBudget) || (ctx.Err() == nil && errors.Is(queryCtx.Err(), context.DeadlineExceeded)) {
			return nil, ErrSessionQueryBudget
		}
		return nil, err
	}
	if err := queryCtx.Err(); err != nil {
		if ctx.Err() == nil {
			return nil, ErrSessionQueryBudget
		}
		return nil, err
	}
	return sessionSnapshots.storeFullRetentionAndPage(s, req, lookup.rootIndex, entry, limit)
}

func sessionLineageWithinBudget(filter store.AnalyticsFilter) bool {
	if len(filter.AuthFiles) == 0 || len(filter.AuthIndices) == 0 {
		return true
	}
	files := len(uniqueAccountHistoryKeys(filter.AuthFiles))
	indices := len(uniqueAccountHistoryKeys(filter.AuthIndices))
	if files == 0 || indices == 0 {
		return true
	}
	providers := max(1, len(uniqueAccountHistoryKeys(filter.Providers)))
	// The shared lineage resolver allocates one scope target per file/index/
	// provider tuple, even when each of the three input lists is independently
	// within the HTTP cap. Divide before comparing to avoid product overflow.
	const maxSessionLineageTargets = 1024
	return files <= maxSessionLineageTargets/indices/providers
}

func (s *Service) buildSessionSnapshot(ctx context.Context, req AnalyticsSessionsRequest, sort string) (*sessionSnapshot, error) {
	window := AnalyticsSessionWindow{FromMS: *req.FromMS, ToMS: *req.ToMS}
	filterReq := Request{FromMS: window.FromMS, ToMS: window.ToMS}
	if req.Filters != nil {
		filterReq.Filters = *req.Filters
	}
	if req.SearchQuery != nil {
		filterReq.SearchQuery = *req.SearchQuery
	}
	if req.SearchAPIKeyHash != nil {
		filterReq.SearchAPIKeyHash = *req.SearchAPIKeyHash
	}
	zone := ""
	if req.Timezone != nil {
		zone = *req.Timezone
	}
	_, loc := resolveCubeLocation(zone)
	baseFilter := buildFilter(filterReq)
	if !sessionLineageWithinBudget(baseFilter) {
		return nil, ErrSessionQueryBudget
	}
	filter, _, err := s.buildAnalyticsFilter(ctx, baseFilter)
	if err != nil {
		return nil, err
	}
	input, watermark, generation, err := s.readSessionInput(ctx, window, filter)
	if err != nil {
		return nil, err
	}
	// All expensive graph reductions and detail construction run after the
	// transaction is closed; subsequent pages never read live event rows.
	snapshot, err := assembleSessionSnapshot(ctx, input, window, watermark, sort, loc, sessionReconcileSecret(s))
	if err != nil {
		return nil, err
	}
	snapshot.generation = generation
	return snapshot, nil
}

func readSessionGenerationTx(ctx context.Context, tx *sql.Tx) (sessionGeneration, error) {
	var gen sessionGeneration
	err := tx.QueryRowContext(ctx, `select retention_gen, pricing_gen from session_consistency_state where id = 1`).Scan(&gen.retentionGen, &gen.pricingGen)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || isMissingOptionalTableErr(err, "session_consistency_state") {
			return sessionGeneration{}, nil
		}
		return sessionGeneration{}, err
	}
	return gen, nil
}

func (s *Service) readSessionGenerationDB(ctx context.Context) (sessionGeneration, error) {
	var gen sessionGeneration
	err := s.store.SQLDB().QueryRowContext(ctx, `select retention_gen, pricing_gen from session_consistency_state where id = 1`).Scan(&gen.retentionGen, &gen.pricingGen)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || isMissingOptionalTableErr(err, "session_consistency_state") {
			return sessionGeneration{}, nil
		}
		return sessionGeneration{}, err
	}
	return gen, nil
}

func (s *Service) readSessionInput(ctx context.Context, window AnalyticsSessionWindow, filter store.AnalyticsFilter) (*sessionInput, int64, sessionGeneration, error) {
	tx, err := s.store.SQLDB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, 0, sessionGeneration{}, err
	}
	defer func() { _ = tx.Rollback() }()
	generation, err := readSessionGenerationTx(ctx, tx)
	if err != nil {
		return nil, 0, sessionGeneration{}, err
	}
	watermark, err := usageeventrepo.SessionEventWatermarkTx(ctx, tx)
	if err != nil {
		return nil, 0, sessionGeneration{}, err
	}
	coverage, err := s.store.UsageArchives.RawCoverageTx(ctx, tx, window.FromMS, window.ToMS)
	if err != nil {
		return nil, 0, sessionGeneration{}, err
	}
	prices, err := s.store.ModelPrices.LoadAllTx(ctx, tx)
	if err != nil && !errors.Is(err, store.ErrUsagePricingCoverageIncomplete) {
		return nil, 0, sessionGeneration{}, err
	}
	pricesAvailable := err == nil
	input := newSessionInput(coverage.RawDeletedEventCount > 0, coverage.Incomplete)
	if err := usageeventrepo.StreamSessionEventsTx(ctx, tx, filter, watermark, func(event usageeventrepo.SessionEvent) error {
		return input.addEvent(event, prices, pricesAvailable)
	}); err != nil {
		return nil, 0, sessionGeneration{}, err
	}
	seeds := make([]usageeventrepo.SessionIdentity, 0, len(input.graph.nodes))
	for id := range input.graph.nodes {
		seeds = append(seeds, id)
	}
	if err := usageeventrepo.StreamSessionAncestorEdgesTx(ctx, tx, watermark, seeds, input.addEdge); err != nil {
		return nil, 0, sessionGeneration{}, err
	}
	if err := tx.Commit(); err != nil {
		return nil, 0, sessionGeneration{}, err
	}
	return input, watermark, generation, nil
}

func (s *Service) buildFullRetentionRootEntry(ctx context.Context, lookup sessionFullLookup) (*sessionFullRootEntry, error) {
	tx, err := s.store.SQLDB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	currentGen, err := readSessionGenerationTx(ctx, tx)
	if err != nil {
		return nil, err
	}
	if currentGen != lookup.generation {
		return nil, ErrSessionExpired
	}
	coverageToMS := max(lookup.windowToMS, time.Now().UnixMilli()+1)
	rawCoverage, err := s.store.UsageArchives.RawCoverageBoundsTx(ctx, tx, 1, coverageToMS)
	if err != nil {
		return nil, err
	}
	retentionStartMS, err := earliestRawUsageEventTimestampMSTx(ctx, tx, lookup.watermark)
	if err != nil {
		return nil, err
	}
	prices, err := s.store.ModelPrices.LoadAllTx(ctx, tx)
	if err != nil && !errors.Is(err, store.ErrUsagePricingCoverageIncomplete) {
		return nil, err
	}
	pricesAvailable := err == nil
	input := newSessionInput(rawCoverage.RawDeletedEventCount > 0, rawCoverage.Incomplete)
	if err := usageeventrepo.StreamSessionTreeFullRetentionTx(ctx, tx, lookup.watermark, lookup.rootIdentity, input.addEdge, func(event usageeventrepo.SessionEvent) error {
		return input.addEvent(event, prices, pricesAvailable)
	}); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return assembleFullRetentionRootEntry(ctx, input, lookup, retentionStartMS)
}

func earliestRawUsageEventTimestampMSTx(ctx context.Context, tx *sql.Tx, watermark int64) (*int64, error) {
	var eventMin sql.NullInt64
	var err error
	if watermark > 0 {
		err = tx.QueryRowContext(ctx, `select min(timestamp_ms) from usage_events where id <= ?`, watermark).Scan(&eventMin)
	} else {
		err = tx.QueryRowContext(ctx, `select min(timestamp_ms) from usage_events`).Scan(&eventMin)
	}
	if err != nil {
		return nil, err
	}
	if !eventMin.Valid || eventMin.Int64 <= 0 {
		return nil, nil
	}
	value := eventMin.Int64
	return &value, nil
}
