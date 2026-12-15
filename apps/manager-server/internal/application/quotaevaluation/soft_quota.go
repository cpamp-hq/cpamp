package quotaevaluation

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"strconv"
	"strings"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/adapters/sqlite/policystore"
	sqliteobs "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/adapters/sqlite/quotaobservation"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
)

// DefaultMaxFreshnessLagMS is the default tolerated usage collector lag
// before UsageWatermark transitions from "current" to "lagging".
const DefaultMaxFreshnessLagMS int64 = 60_000

const (
	WatermarkStateCurrent      = "current"
	WatermarkStateWarming      = "warming"
	WatermarkStateLagging      = "lagging"
	WatermarkStateDisconnected = "disconnected"
	WatermarkStateGap          = "gap"
	WatermarkStateUnknown      = "unknown"

	SoftHoldStateBlocked         = "blocked"
	SoftHoldStateCoverageBlocked = "coverage_blocked"

	CoverageComplete    = "complete"
	CoverageIncomplete  = "incomplete"
	CoverageUnknown     = "unknown"
	CoverageUnavailable = "unavailable"
)

// UsageFreshnessSnapshot captures live collector readiness and continuity state.
type UsageFreshnessSnapshot struct {
	Present              bool
	Phase                string
	SourceContinuityRisk bool
	PendingItems         int
	PendingSince         int64
	PersistenceBlocked   bool
	PostCommitUncertain  int64
	DeadLetters          int64
	MaxFreshnessLagMS    int64
}

// UsageFreshnessProbe queries live collector state when wired into
// freshkeys.Service or governance.Service.
type UsageFreshnessProbe func(context.Context) UsageFreshnessSnapshot

// ResolveFreshnessSnapshot calls probe when non-nil and marks Present = true.
func ResolveFreshnessSnapshot(ctx context.Context, probe UsageFreshnessProbe) UsageFreshnessSnapshot {
	if probe == nil {
		return UsageFreshnessSnapshot{}
	}
	snap := probe(ctx)
	snap.Present = true
	return snap
}

// UsageWatermark summarizes live usage freshness and projection completeness.
type UsageWatermark struct {
	State                string `json:"state"`
	Reason               string `json:"reason,omitempty"`
	EvaluatedAtMS        int64  `json:"evaluatedAtMs"`
	LastProcessedEventID int64  `json:"lastProcessedEventId,omitempty"`
	MaxEventID           int64  `json:"maxEventId,omitempty"`
	MaxFreshnessLagMS    int64  `json:"maxFreshnessLagMs,omitempty"`
}

// WatermarkEvaluation bundles the public UsageWatermark with SQLite projection
// and collection-start metadata for downstream soft-quota projection.
type WatermarkEvaluation struct {
	Watermark                      UsageWatermark
	CollectionStartedAtMS          int64
	ProjectionFound                bool
	ProjectionSchemaVersion        int
	ProjectionStatus               string
	ProjectionLastProcessedEventID int64
}

func EvaluateUsageWatermarkTx(ctx context.Context, tx *sql.Tx, nowMS int64, snap UsageFreshnessSnapshot) (WatermarkEvaluation, error) {
	maxLag := snap.MaxFreshnessLagMS
	if maxLag <= 0 {
		maxLag = DefaultMaxFreshnessLagMS
	}
	probeActive := snap.Present || snap.Phase != "" || snap.SourceContinuityRisk ||
		snap.PendingItems > 0 || snap.PendingSince > 0 || snap.PersistenceBlocked ||
		snap.PostCommitUncertain > 0 || snap.DeadLetters > 0

	var projSchemaVersion int
	var projStatus string
	var projLastProcessed int64
	var projBindingRev int64
	projFound := true
	err := tx.QueryRowContext(ctx, `select schema_version, status, last_processed_event_id, binding_revision
		from gateway_usage_identity_projection_state where state_name = 'canonical_identity_v1'`).
		Scan(&projSchemaVersion, &projStatus, &projLastProcessed, &projBindingRev)
	if errors.Is(err, sql.ErrNoRows) {
		projFound = false
	} else if err != nil {
		return WatermarkEvaluation{}, err
	}

	var maxEventID int64
	if err := tx.QueryRowContext(ctx, `select coalesce(max(id), 0) from usage_events`).Scan(&maxEventID); err != nil {
		return WatermarkEvaluation{}, err
	}

	var collectionStartedAtMS int64
	var monitoringDisabledGap bool
	var unreplayedGap bool

	rows, err := tx.QueryContext(ctx, `select key, value from settings where key in (?, ?, ?)`,
		sqlite.FreshUsageCollectionStartedAtMSKey,
		sqlite.FreshUsageMonitoringDisabledGapKey,
		sqlite.FreshUsageUnreplayedGapKey)
	if err != nil {
		return WatermarkEvaluation{}, err
	}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			_ = rows.Close()
			return WatermarkEvaluation{}, err
		}
		trimmed := strings.TrimSpace(v)
		switch k {
		case sqlite.FreshUsageCollectionStartedAtMSKey:
			if parsed, parseErr := strconv.ParseInt(trimmed, 10, 64); parseErr == nil && parsed > 0 {
				collectionStartedAtMS = parsed
			}
		case sqlite.FreshUsageMonitoringDisabledGapKey:
			if trimmed != "" && trimmed != "0" {
				monitoringDisabledGap = true
			}
		case sqlite.FreshUsageUnreplayedGapKey:
			if trimmed != "" && trimmed != "0" {
				unreplayedGap = true
			}
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return WatermarkEvaluation{}, err
	}
	_ = rows.Close()

	state := WatermarkStateCurrent
	reason := "current"

	switch {
	case snap.PersistenceBlocked:
		state = WatermarkStateDisconnected
		reason = "collector_persistence_blocked"
	case probeActive && (snap.Phase == "stopped" || snap.Phase == "error"):
		state = WatermarkStateDisconnected
		if snap.Phase == "error" {
			reason = "collector_error"
		} else {
			reason = "collector_stopped"
		}
	case probeActive && (snap.Phase == "starting" || snap.Phase == "awaiting_runtime"):
		state = WatermarkStateWarming
		reason = "collector_" + snap.Phase
	case monitoringDisabledGap:
		state = WatermarkStateGap
		reason = "monitoring_disabled_gap"
	case unreplayedGap:
		state = WatermarkStateGap
		reason = "unreplayed_usage_gap"
	case snap.SourceContinuityRisk:
		state = WatermarkStateGap
		reason = "source_continuity_risk"
	case snap.PostCommitUncertain > 0:
		state = WatermarkStateGap
		reason = "post_commit_uncertain"
	case snap.DeadLetters > 0:
		state = WatermarkStateGap
		reason = "collector_dead_letters"
	case !projFound:
		state = WatermarkStateUnknown
		reason = "projection_unavailable"
	case projSchemaVersion != 1 || projStatus != "ready":
		state = WatermarkStateLagging
		reason = "projection_not_ready"
	case projLastProcessed < maxEventID:
		state = WatermarkStateLagging
		reason = "projection_lagging"
	case snap.PendingItems > 0 && snap.PendingSince > 0 && nowMS-snap.PendingSince > maxLag:
		state = WatermarkStateLagging
		reason = "collector_pending_lag"
	case snap.Present && snap.Phase != "running":
		state = WatermarkStateUnknown
		reason = "collector_phase_unknown"
	}

	return WatermarkEvaluation{
		Watermark: UsageWatermark{
			State:                state,
			Reason:               reason,
			EvaluatedAtMS:        nowMS,
			LastProcessedEventID: projLastProcessed,
			MaxEventID:           maxEventID,
			MaxFreshnessLagMS:    maxLag,
		},
		CollectionStartedAtMS:          collectionStartedAtMS,
		ProjectionFound:                projFound,
		ProjectionSchemaVersion:        projSchemaVersion,
		ProjectionStatus:               projStatus,
		ProjectionLastProcessedEventID: projLastProcessed,
	}, nil
}

// FirstUseAnchorSeed records a newly derived first_use anchor ready to persist
// into gateway_quota_first_use_anchors outside a read-only transaction.
type FirstUseAnchorSeed struct {
	SubjectType   string
	SubjectID     string
	Basis         string
	FirstUsedAtMS int64
}

// ResolveRuleFirstUseAnchorTx loads a cached first_use anchor or falls back to
// EarliestUsageTimestampTx across committed usage events. When deriving an
// uncached anchor, SeedAnchor is emitted ONLY if pre-anchor coverage across
// [floor, earliest) is proven complete so degraded/incomplete history is never
// locked into gateway_quota_first_use_anchors.
func ResolveRuleFirstUseAnchorTx(
	ctx context.Context,
	tx *sql.Tx,
	subjectType string,
	subjectID string,
	apiKeyIDs []identity.APIKeyID,
	modelSelector string,
	highWater int64,
	evalWatermark WatermarkEvaluation,
	allMembersNativeAndBornAfterCollection bool,
	minMemberCreatedAtMS int64,
) (anchorMS int64, seed *FirstUseAnchorSeed, preAnchorIncomplete bool, err error) {
	basis := policystore.FirstUseBasis(modelSelector)
	cached, found, err := policystore.LoadFirstUseAnchorTx(ctx, tx, subjectType, subjectID, basis)
	if err != nil {
		return 0, nil, false, err
	}
	if found && cached > 0 {
		return cached, nil, false, nil
	}
	earliest, ok, err := sqliteobs.EarliestUsageTimestampTx(ctx, tx, apiKeyIDs, modelSelector, highWater)
	if err != nil {
		return 0, nil, false, err
	}
	if !ok || earliest <= 0 {
		return 0, nil, false, nil
	}
	incomplete, err := isPreAnchorHistoryIncompleteTx(ctx, tx, earliest, evalWatermark, allMembersNativeAndBornAfterCollection, minMemberCreatedAtMS)
	if err != nil {
		return 0, nil, false, err
	}
	if incomplete {
		return earliest, nil, true, nil
	}
	return earliest, &FirstUseAnchorSeed{
		SubjectType:   subjectType,
		SubjectID:     subjectID,
		Basis:         basis,
		FirstUsedAtMS: earliest,
	}, false, nil
}

func isPreAnchorHistoryIncompleteTx(
	ctx context.Context,
	tx *sql.Tx,
	earliestTS int64,
	evalWatermark WatermarkEvaluation,
	allMembersNativeAndBornAfterCollection bool,
	minMemberCreatedAtMS int64,
) (bool, error) {
	wm := evalWatermark.Watermark
	if wm.State != WatermarkStateCurrent ||
		!evalWatermark.ProjectionFound ||
		evalWatermark.ProjectionSchemaVersion != 1 ||
		evalWatermark.ProjectionStatus != "ready" ||
		evalWatermark.ProjectionLastProcessedEventID < wm.MaxEventID {
		return true, nil
	}
	if evalWatermark.CollectionStartedAtMS > 0 && !allMembersNativeAndBornAfterCollection {
		return true, nil
	}
	floorMS := int64(0)
	if allMembersNativeAndBornAfterCollection {
		if minMemberCreatedAtMS > 0 && minMemberCreatedAtMS <= earliestTS {
			floorMS = minMemberCreatedAtMS
		} else if evalWatermark.CollectionStartedAtMS > 0 && evalWatermark.CollectionStartedAtMS <= earliestTS {
			floorMS = evalWatermark.CollectionStartedAtMS
		}
	}
	if evalWatermark.CollectionStartedAtMS > 0 && evalWatermark.CollectionStartedAtMS > floorMS {
		return true, nil
	}
	incompleteDay, err := sqliteobs.HasIncompleteCoverageDaysTx(ctx, tx, floorMS, earliestTS)
	if err != nil {
		return false, err
	}
	if incompleteDay {
		return true, nil
	}
	archiveDeleted, err := sqliteobs.HasArchiveDeletedCoverageTx(ctx, tx, floorMS, earliestTS)
	if err != nil {
		return false, err
	}
	if archiveDeleted {
		return true, nil
	}
	return false, nil
}

type SoftRuleEvalInput struct {
	SubjectType                            string
	SubjectID                              string
	APIKeyIDs                              []identity.APIKeyID
	AllMembersNativeAndBornAfterCollection bool
	MinMemberCreatedAtMS                   int64
	Rule                                   resourcepolicy.QuotaRule
	NowMS                                  int64
	EvalWatermark                          WatermarkEvaluation
}

type SoftRuleEvaluation struct {
	RuleID           resourcepolicy.RuleID
	Metric           resourcepolicy.Metric
	ModelSelector    string
	Limit            int64
	Used             int64
	WindowStartMS    int64
	WindowEndMS      int64
	ResumesAtMS      int64
	FirstUseAnchorMS int64
	Blocked          bool
	State            string
	Reason           string
	CoverageStatus   string
	SeedAnchor       *FirstUseAnchorSeed
}

func watermarkCoverageStatus(watermarkState string) string {
	switch watermarkState {
	case WatermarkStateDisconnected:
		return CoverageUnavailable
	case WatermarkStateGap:
		return CoverageIncomplete
	default:
		return CoverageUnknown
	}
}

// EvaluateSoftRuleTx is the single authoritative soft-rule evaluator shared by
// freshkeys.Service.BuildPolicySnapshot and governance.Service.GetKeyEffectivePolicy.
func EvaluateSoftRuleTx(ctx context.Context, tx *sql.Tx, in SoftRuleEvalInput) (SoftRuleEvaluation, error) {
	res := SoftRuleEvaluation{
		RuleID:        in.Rule.ID,
		Metric:        in.Rule.Metric,
		ModelSelector: in.Rule.ModelSelector,
		Limit:         in.Rule.LimitValue,
	}

	wm := in.EvalWatermark.Watermark
	highWater := in.EvalWatermark.ProjectionLastProcessedEventID
	if highWater < 0 {
		highWater = 0
	}

	var firstUseAnchorMS int64
	var preAnchorIncomplete bool
	if in.Rule.Window.Kind == resourcepolicy.WindowFirstUse {
		anchor, seed, preIncomplete, err := ResolveRuleFirstUseAnchorTx(
			ctx, tx, in.SubjectType, in.SubjectID, in.APIKeyIDs, in.Rule.ModelSelector, highWater,
			in.EvalWatermark, in.AllMembersNativeAndBornAfterCollection, in.MinMemberCreatedAtMS,
		)
		if err != nil {
			return SoftRuleEvaluation{}, err
		}
		firstUseAnchorMS = anchor
		preAnchorIncomplete = preIncomplete
		res.FirstUseAnchorMS = anchor
		res.SeedAnchor = seed
	}

	win, started, winErr := resourcepolicy.ResolveWindowWithAnchor(in.Rule.Window, in.NowMS, firstUseAnchorMS)
	if winErr != nil || in.NowMS <= 0 || in.NowMS == math.MaxInt64 {
		res.Blocked = true
		res.State = SoftHoldStateCoverageBlocked
		res.Reason = "window_unresolvable"
		res.CoverageStatus = CoverageUnknown
		res.ResumesAtMS = 0
		return res, nil
	}

	if !started {
		if wm.State != WatermarkStateCurrent {
			res.Blocked = true
			res.State = SoftHoldStateCoverageBlocked
			res.Reason = wm.Reason
			res.CoverageStatus = watermarkCoverageStatus(wm.State)
			res.ResumesAtMS = 0
			return res, nil
		}
		floorMS := int64(0)
		if in.AllMembersNativeAndBornAfterCollection && in.MinMemberCreatedAtMS > 0 {
			floorMS = in.MinMemberCreatedAtMS
		}
		incompleteDay, err := sqliteobs.HasIncompleteCoverageDaysTx(ctx, tx, floorMS, in.NowMS+1)
		if err != nil {
			return SoftRuleEvaluation{}, err
		}
		if incompleteDay {
			res.Blocked = true
			res.State = SoftHoldStateCoverageBlocked
			res.Reason = "usage_coverage_incomplete_day"
			res.CoverageStatus = CoverageIncomplete
			res.ResumesAtMS = 0
			return res, nil
		}
		archiveDeleted, err := sqliteobs.HasArchiveDeletedCoverageTx(ctx, tx, floorMS, in.NowMS+1)
		if err != nil {
			return SoftRuleEvaluation{}, err
		}
		if archiveDeleted {
			res.Blocked = true
			res.State = SoftHoldStateCoverageBlocked
			res.Reason = "usage_archive_deleted"
			res.CoverageStatus = CoverageIncomplete
			res.ResumesAtMS = 0
			return res, nil
		}
		if in.EvalWatermark.CollectionStartedAtMS > 0 && !in.AllMembersNativeAndBornAfterCollection {
			res.Blocked = true
			res.State = SoftHoldStateCoverageBlocked
			res.Reason = "collection_started_after_window"
			res.CoverageStatus = CoverageIncomplete
			res.ResumesAtMS = 0
			return res, nil
		}
		res.Blocked = false
		res.CoverageStatus = CoverageComplete
		return res, nil
	}

	res.WindowStartMS = win.StartMS
	res.WindowEndMS = win.EndMS
	cappedEnd := min(win.EndMS, in.NowMS+1)

	coverageFloor := win.StartMS
	if res.SeedAnchor != nil || preAnchorIncomplete {
		coverageFloor = 0
	}
	if in.AllMembersNativeAndBornAfterCollection {
		if in.MinMemberCreatedAtMS > coverageFloor && (!preAnchorIncomplete || win.StartMS >= in.MinMemberCreatedAtMS) {
			coverageFloor = in.MinMemberCreatedAtMS
		} else if in.EvalWatermark.CollectionStartedAtMS > coverageFloor && (!preAnchorIncomplete || win.StartMS >= in.EvalWatermark.CollectionStartedAtMS) {
			coverageFloor = in.EvalWatermark.CollectionStartedAtMS
		}
	}

	incompleteDay, err := sqliteobs.HasIncompleteCoverageDaysTx(ctx, tx, coverageFloor, cappedEnd)
	if err != nil {
		return SoftRuleEvaluation{}, err
	}
	archiveDeleted, err := sqliteobs.HasArchiveDeletedCoverageTx(ctx, tx, coverageFloor, cappedEnd)
	if err != nil {
		return SoftRuleEvaluation{}, err
	}

	collectionGap := false
	if in.EvalWatermark.CollectionStartedAtMS > 0 && in.EvalWatermark.CollectionStartedAtMS > coverageFloor {
		collectionGap = true
	}

	var used int64
	var tokenIncomplete bool
	var modelIncomplete bool
	var overflow bool
	var sourceIncomplete bool

	if in.EvalWatermark.ProjectionFound && in.EvalWatermark.ProjectionSchemaVersion == 1 {
		obs, obsErr := sqliteobs.ObservePoolTx(ctx, tx, in.APIKeyIDs, in.Rule.Metric, in.Rule.ModelSelector, highWater, win.StartMS, cappedEnd)
		if obsErr != nil && !errors.Is(obsErr, sqliteobs.ErrSourceIncomplete) {
			return SoftRuleEvaluation{}, obsErr
		}
		if errors.Is(obsErr, sqliteobs.ErrSourceIncomplete) {
			sourceIncomplete = true
		}
		tokenIncomplete = obs.TokenIncomplete
		modelIncomplete = obs.ModelIncomplete
		overflow = obs.Overflow
		if !obs.Overflow {
			if in.Rule.Metric == resourcepolicy.MetricRequest {
				used = obs.Count
			} else if obs.TokenSum != nil {
				used = *obs.TokenSum
			}
		}
	}
	res.Used = used

	coverageStatus := CoverageComplete
	coverageReason := ""
	switch {
	case wm.State != WatermarkStateCurrent:
		coverageStatus = watermarkCoverageStatus(wm.State)
		coverageReason = wm.Reason
	case sourceIncomplete:
		coverageStatus = CoverageIncomplete
		coverageReason = "usage_source_incomplete"
	case overflow:
		coverageStatus = CoverageUnknown
		coverageReason = "observation_overflow"
	case incompleteDay:
		coverageStatus = CoverageIncomplete
		coverageReason = "usage_coverage_incomplete_day"
	case archiveDeleted:
		coverageStatus = CoverageIncomplete
		coverageReason = "usage_archive_deleted"
	case collectionGap:
		coverageStatus = CoverageIncomplete
		coverageReason = "collection_started_after_window"
	case in.Rule.Metric == resourcepolicy.MetricToken && tokenIncomplete:
		coverageStatus = CoverageIncomplete
		coverageReason = "token_evidence_incomplete"
	case in.Rule.ModelSelector != "" && modelIncomplete:
		coverageStatus = CoverageIncomplete
		coverageReason = "model_evidence_incomplete"
	case preAnchorIncomplete:
		coverageStatus = CoverageIncomplete
		coverageReason = "pre_anchor_coverage_incomplete"
	}
	res.CoverageStatus = coverageStatus

	// Lower-bound exceedance wins even when coverage/watermark is incomplete or lagging
	// (including missing source rows when !overflow and remaining rows already reach limit).
	if !overflow && used >= in.Rule.LimitValue {
		res.Blocked = true
		res.State = SoftHoldStateBlocked
		res.Reason = "soft_quota_exceeded"
		if coverageStatus == CoverageComplete {
			switch in.Rule.Window.Kind {
			case resourcepolicy.WindowFixed, resourcepolicy.WindowFirstUse:
				res.ResumesAtMS = win.EndMS
			case resourcepolicy.WindowLifetime:
				res.ResumesAtMS = 0
			case resourcepolicy.WindowRolling:
				if in.Rule.Window.DurationMS != nil {
					recoveryMS, ok, recErr := sqliteobs.ComputeRollingRecoveryAtMSTx(
						ctx, tx, in.APIKeyIDs, in.Rule.Metric, in.Rule.ModelSelector,
						in.Rule.LimitValue, *in.Rule.Window.DurationMS, highWater, win.StartMS, cappedEnd,
					)
					if recErr != nil {
						return SoftRuleEvaluation{}, recErr
					}
					if ok {
						res.ResumesAtMS = recoveryMS
					}
				}
			}
		} else {
			res.ResumesAtMS = 0
		}
		return res, nil
	}

	if coverageStatus != CoverageComplete {
		res.Blocked = true
		res.State = SoftHoldStateCoverageBlocked
		res.Reason = coverageReason
		res.ResumesAtMS = 0
		return res, nil
	}

	res.Blocked = false
	return res, nil
}
