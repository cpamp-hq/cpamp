package monitoring

import (
	"bytes"
	"compress/zlib"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strings"
	"time"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/codexquota"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/credentiallineage"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	quotasnapshotrepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/quotasnapshot"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/usageevent"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/usagemonitoring"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/pricing"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/store"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usage"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usageidentity"
)

const (
	defaultQuotaHistoryDays               = 30
	maxQuotaHistoryDays                   = 90
	defaultQuotaHistoryPageLimit          = 12
	maxQuotaHistoryPageLimit              = 30
	maxQuotaDetailCycleSnapshots          = 10000
	maxQuotaDetailCycleEvents             = 50000
	quotaHistoryQueryTimeout              = 30 * time.Second
	maxQuotaProjectionTailScanIDSpan      = 200_000
	maxQuotaHistoryCursorBytes            = 32768
	maxQuotaHistoryCursorRawBytes         = 262144
	maxQuotaHistoryCursorIDs              = 20000
	quotaHistoryCursorBinaryVersion1      = byte(0x01)
	quotaHistoryCursorBinaryVersion1Trunc = byte(0x02)
	quotaScopeDisclaimerInstance          = "instance_observed_only"
)

// ErrInvalidQuotaHistoryInput marks client-supplied validation failures
// (malformed cursor, out-of-bounds range, or missing credential identity).
var ErrInvalidQuotaHistoryInput = errors.New("invalid quota history request")

// QuotaHistoryAccountTarget identifies the credential whose quota history is requested.
type QuotaHistoryAccountTarget struct {
	AccountSnapshot       string `json:"account_snapshot,omitempty"`
	AuthLabelSnapshot     string `json:"auth_label_snapshot,omitempty"`
	AuthFileSnapshot      string `json:"auth_file_snapshot,omitempty"`
	AuthProviderSnapshot  string `json:"auth_provider_snapshot,omitempty"`
	AuthAccountIDSnapshot string `json:"auth_account_id_snapshot,omitempty"`
	AuthProjectIDSnapshot string `json:"auth_project_id_snapshot,omitempty"`
	AuthIndex             string `json:"auth_index,omitempty"`
	Source                string `json:"source,omitempty"`
}

// QuotaHistoryRequest queries historical quota cycles and per-pp yield for one account.
type QuotaHistoryRequest struct {
	Account          QuotaHistoryAccountTarget `json:"account"`
	Provider         string                    `json:"provider,omitempty"`
	LogicalWindowID  int64                     `json:"logical_window_id,omitempty"`
	ActivationID     int64                     `json:"activation_id,omitempty"`
	ProviderWindowID string                    `json:"provider_window_id,omitempty"`
	ModelScopeKey    string                    `json:"model_scope_key,omitempty"`
	Days             int                       `json:"days,omitempty"`
	FromMS           int64                     `json:"from_ms,omitempty"`
	ToMS             int64                     `json:"to_ms,omitempty"`
	Limit            int                       `json:"limit,omitempty"`
	Cursor           string                    `json:"cursor,omitempty"`
	DetailCycleID    int64                     `json:"detail_cycle_id,omitempty"`
}

// QuotaHistoryActivationItem describes one activation generation of a logical window.
type QuotaHistoryActivationItem struct {
	ID              int64  `json:"id"`
	Generation      int    `json:"generation"`
	Status          string `json:"status"`
	ActivatedAtMS   int64  `json:"activated_at_ms"`
	DeactivatedAtMS *int64 `json:"deactivated_at_ms,omitempty"`
	CycleCount      int    `json:"cycle_count"`
}

// QuotaHistoryWindowItem describes one logical quota window selectable in the history view.
type QuotaHistoryWindowItem struct {
	LogicalWindowID  int64                        `json:"logical_window_id"`
	Provider         string                       `json:"provider"`
	ProviderWindowID string                       `json:"provider_window_id"`
	WindowLabel      string                       `json:"window_label,omitempty"`
	WindowKind       string                       `json:"window_kind"`
	WindowMode       string                       `json:"window_mode"`
	ModelScopeKind   string                       `json:"model_scope_kind"`
	ModelScopeKey    string                       `json:"model_scope_key,omitempty"`
	ModelIDs         []string                     `json:"model_ids,omitempty"`
	Availability     string                       `json:"availability"`
	Generation       int                          `json:"generation"`
	FirstSeenAtMS    int64                        `json:"first_seen_at_ms"`
	LastSeenAtMS     int64                        `json:"last_seen_at_ms"`
	Activations      []QuotaHistoryActivationItem `json:"activations"`
}

// QuotaHistoryAdjacentComparison compares a cycle against its immediate predecessor
// in the same activation generation.
type QuotaHistoryAdjacentComparison struct {
	PreviousCycleID        int64    `json:"previous_cycle_id"`
	PreviousActualStartMS  int64    `json:"previous_actual_start_ms"`
	PreviousActualEndMS    *int64   `json:"previous_actual_end_ms,omitempty"`
	PreviousTotalTokens    int64    `json:"previous_total_tokens"`
	PreviousTotalRequests  int64    `json:"previous_total_requests"`
	PreviousObservedDropPP *float64 `json:"previous_observed_drop_pp,omitempty"`
	TokensDelta            int64    `json:"tokens_delta"`
	TokensDeltaRatio       *float64 `json:"tokens_delta_ratio,omitempty"`
	RequestsDelta          int64    `json:"requests_delta"`
	ObservedDropPPDelta    *float64 `json:"observed_drop_pp_delta,omitempty"`
}

// QuotaHistoryCycleItem summarizes one cycle in the paginated history list.
type QuotaHistoryCycleItem struct {
	CycleID               int64                           `json:"cycle_id"`
	LogicalWindowID       int64                           `json:"logical_window_id"`
	ActivationID          int64                           `json:"activation_id"`
	ActivationGeneration  int                             `json:"activation_generation"`
	Provider              string                          `json:"provider"`
	ProviderWindowID      string                          `json:"provider_window_id"`
	WindowLabel           string                          `json:"window_label,omitempty"`
	WindowKind            string                          `json:"window_kind"`
	WindowMode            string                          `json:"window_mode"`
	ModelScopeKind        string                          `json:"model_scope_kind"`
	ModelScopeKey         string                          `json:"model_scope_key,omitempty"`
	ModelIDs              []string                        `json:"model_ids,omitempty"`
	State                 string                          `json:"state"`
	BoundaryAccuracy      string                          `json:"boundary_accuracy"`
	EndReason             string                          `json:"end_reason,omitempty"`
	ScheduledStartMS      *int64                          `json:"scheduled_start_ms,omitempty"`
	ScheduledEndMS        *int64                          `json:"scheduled_end_ms,omitempty"`
	ActualStartMS         int64                           `json:"actual_start_ms"`
	ActualEndMS           *int64                          `json:"actual_end_ms,omitempty"`
	EffectiveEndMS        int64                           `json:"effective_end_ms"`
	DurationSeconds       *int64                          `json:"duration_seconds,omitempty"`
	SnapshotCount         int                             `json:"snapshot_count"`
	SnapshotCountCapped   bool                            `json:"snapshot_count_capped,omitempty"`
	FirstObservedAtMS     *int64                          `json:"first_observed_at_ms,omitempty"`
	LastObservedAtMS      *int64                          `json:"last_observed_at_ms,omitempty"`
	FirstRemainingPercent *float64                        `json:"first_remaining_percent,omitempty"`
	LastRemainingPercent  *float64                        `json:"last_remaining_percent,omitempty"`
	ObservedDropPP        *float64                        `json:"observed_drop_pp,omitempty"`
	PlanType              string                          `json:"plan_type,omitempty"`
	ScopeMatchStatus      string                          `json:"scope_match_status"`
	UnmatchedRequests     int64                           `json:"unmatched_requests,omitempty"`
	IsLineageAncestor     bool                            `json:"is_lineage_ancestor,omitempty"`
	HasLineageOverlap     bool                            `json:"has_lineage_overlap,omitempty"`
	Usage                 QuotaYieldUsageBucket           `json:"usage"`
	AdjacentComparison    *QuotaHistoryAdjacentComparison `json:"adjacent_comparison,omitempty"`
}

// QuotaHistoryCycleDetail holds the full drop-segment & curve breakdown for one selected cycle.
type QuotaHistoryCycleDetail struct {
	CycleID            int64  `json:"cycle_id"`
	LogicalWindowID    int64  `json:"logical_window_id"`
	ActivationID       int64  `json:"activation_id"`
	SnapshotCount      int    `json:"snapshot_count"`
	SnapshotsTruncated bool   `json:"snapshots_truncated"`
	EventsTruncated    bool   `json:"events_truncated"`
	DegradedReason     string `json:"degraded_reason,omitempty"`
	QuotaYieldResult
}

// QuotaHistoryResponse is returned by POST /v0/management/monitoring/quota-history.
type QuotaHistoryResponse struct {
	GeneratedAtMS        int64                    `json:"generated_at_ms"`
	AccountKey           string                   `json:"account_key"`
	Provider             string                   `json:"provider"`
	FromMS               int64                    `json:"from_ms"`
	ToMS                 int64                    `json:"to_ms"`
	ScopeDisclaimer      string                   `json:"scope_disclaimer"`
	SelectedWindowID     int64                    `json:"selected_window_id,omitempty"`
	SelectedActivationID int64                    `json:"selected_activation_id,omitempty"`
	Windows              []QuotaHistoryWindowItem `json:"windows"`
	Cycles               []QuotaHistoryCycleItem  `json:"cycles"`
	Detail               *QuotaHistoryCycleDetail `json:"detail,omitempty"`
	HasMore              bool                     `json:"has_more"`
	CyclesTruncated      bool                     `json:"cycles_truncated,omitempty"`
	NextCursor           string                   `json:"next_cursor,omitempty"`
	PricingUnavailable   bool                     `json:"pricing_unavailable"`
}

// quotaHistoryCursor pins the query range AND the remaining ordered cycle IDs
// snapshotted atomically on page 1 (up to maxQuotaHistoryCursorIDs), so live lifecycle
// mutations to actual_start_ms or actual_end_ms can never shift, skip, or duplicate cycles
// across subsequent pages.
type quotaHistoryCursor struct {
	FromMS       int64   `json:"f"`
	ToMS         int64   `json:"t"`
	RemainingIDs []int64 `json:"ids"`
	Truncated    bool    `json:"tr,omitempty"`
}

func encodeQuotaHistoryCursorV1(fromMS, toMS int64, remainingIDs []int64, truncated bool) (string, error) {
	versionByte := quotaHistoryCursorBinaryVersion1
	if truncated {
		versionByte = quotaHistoryCursorBinaryVersion1Trunc
	}
	raw := make([]byte, 0, 1+24+len(remainingIDs)*3)
	raw = append(raw, versionByte)
	raw = binary.AppendVarint(raw, fromMS)
	raw = binary.AppendVarint(raw, toMS)
	raw = binary.AppendUvarint(raw, uint64(len(remainingIDs)))
	var prev int64
	for _, id := range remainingIDs {
		raw = binary.AppendVarint(raw, id-prev)
		prev = id
	}

	var buf bytes.Buffer
	zw := zlib.NewWriter(&buf)
	if _, err := zw.Write(raw); err != nil {
		_ = zw.Close()
		return "", err
	}
	if err := zw.Close(); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf.Bytes()), nil
}

func encodeQuotaHistoryCursor(fromMS, toMS int64, remainingIDs []int64, truncated bool) (string, bool, error) {
	if len(remainingIDs) > maxQuotaHistoryCursorIDs {
		remainingIDs = remainingIDs[:maxQuotaHistoryCursorIDs]
		truncated = true
	}
	if len(remainingIDs) == 0 {
		return "", truncated, nil
	}
	for {
		encoded, err := encodeQuotaHistoryCursorV1(fromMS, toMS, remainingIDs, truncated)
		if err != nil {
			return "", truncated, err
		}
		if len(encoded) <= maxQuotaHistoryCursorBytes {
			return encoded, truncated, nil
		}
		if len(remainingIDs) == 1 {
			return "", true, errors.New("quota history cursor exceeds byte budget")
		}
		remainingIDs = remainingIDs[:len(remainingIDs)/2]
		truncated = true
	}
}

func decodeQuotaHistoryCursor(encoded string) (*quotaHistoryCursor, error) {
	trimmed := strings.TrimSpace(encoded)
	if trimmed == "" {
		return nil, nil
	}
	if len(trimmed) > maxQuotaHistoryCursorBytes*2 {
		return nil, fmt.Errorf("%w: invalid cursor", ErrInvalidQuotaHistoryInput)
	}
	compressed, err := base64.RawURLEncoding.DecodeString(trimmed)
	if err != nil || len(compressed) == 0 || len(compressed) > maxQuotaHistoryCursorBytes {
		return nil, fmt.Errorf("%w: invalid cursor", ErrInvalidQuotaHistoryInput)
	}
	var payload []byte
	if zr, zErr := zlib.NewReader(bytes.NewReader(compressed)); zErr == nil {
		limited, readErr := io.ReadAll(io.LimitReader(zr, maxQuotaHistoryCursorRawBytes+1))
		_ = zr.Close()
		if readErr != nil || len(limited) == 0 || len(limited) > maxQuotaHistoryCursorRawBytes {
			return nil, fmt.Errorf("%w: invalid cursor", ErrInvalidQuotaHistoryInput)
		}
		payload = limited
	} else {
		payload = compressed
	}

	var cur quotaHistoryCursor
	if len(payload) > 0 && (payload[0] == quotaHistoryCursorBinaryVersion1 || payload[0] == quotaHistoryCursorBinaryVersion1Trunc) {
		truncatedFlag := payload[0] == quotaHistoryCursorBinaryVersion1Trunc
		r := bytes.NewReader(payload[1:])
		fromMS, err := binary.ReadVarint(r)
		if err != nil {
			return nil, fmt.Errorf("%w: invalid cursor", ErrInvalidQuotaHistoryInput)
		}
		toMS, err := binary.ReadVarint(r)
		if err != nil {
			return nil, fmt.Errorf("%w: invalid cursor", ErrInvalidQuotaHistoryInput)
		}
		count, err := binary.ReadUvarint(r)
		if err != nil || count == 0 || count > uint64(maxQuotaHistoryCursorIDs) {
			return nil, fmt.Errorf("%w: invalid cursor", ErrInvalidQuotaHistoryInput)
		}
		ids := make([]int64, 0, int(count))
		var prev int64
		for i := uint64(0); i < count; i++ {
			delta, err := binary.ReadVarint(r)
			if err != nil {
				return nil, fmt.Errorf("%w: invalid cursor", ErrInvalidQuotaHistoryInput)
			}
			id := prev + delta
			ids = append(ids, id)
			prev = id
		}
		if r.Len() != 0 {
			return nil, fmt.Errorf("%w: invalid cursor", ErrInvalidQuotaHistoryInput)
		}
		cur = quotaHistoryCursor{
			FromMS:       fromMS,
			ToMS:         toMS,
			RemainingIDs: ids,
			Truncated:    truncatedFlag,
		}
	} else {
		if err := json.Unmarshal(payload, &cur); err != nil {
			return nil, fmt.Errorf("%w: invalid cursor", ErrInvalidQuotaHistoryInput)
		}
	}

	if cur.FromMS <= 0 ||
		cur.ToMS <= cur.FromMS ||
		len(cur.RemainingIDs) == 0 ||
		len(cur.RemainingIDs) > maxQuotaHistoryCursorIDs {
		return nil, fmt.Errorf("%w: invalid cursor", ErrInvalidQuotaHistoryInput)
	}
	maxSpanMS := int64(maxQuotaHistoryDays) * 24 * int64(time.Hour/time.Millisecond)
	if cur.ToMS-cur.FromMS > maxSpanMS {
		return nil, fmt.Errorf("%w: invalid cursor", ErrInvalidQuotaHistoryInput)
	}
	seen := make(map[int64]struct{}, len(cur.RemainingIDs))
	for _, id := range cur.RemainingIDs {
		if id <= 0 {
			return nil, fmt.Errorf("%w: invalid cursor", ErrInvalidQuotaHistoryInput)
		}
		if _, dup := seen[id]; dup {
			return nil, fmt.Errorf("%w: invalid cursor", ErrInvalidQuotaHistoryInput)
		}
		seen[id] = struct{}{}
	}
	return &cur, nil
}
// ValidateQuotaHistoryCursor checks whether an optional pagination cursor is well-formed.
func ValidateQuotaHistoryCursor(encoded string) error {
	_, err := decodeQuotaHistoryCursor(encoded)
	return err
}

// QuotaHistory queries historical quota cycles, adjacent comparisons, and detailed
// drop-segment yield for one authorized credential.
func (s *Service) QuotaHistory(ctx context.Context, req QuotaHistoryRequest) (QuotaHistoryResponse, error) {
	queryCtx, cancel := context.WithTimeout(ctx, quotaHistoryQueryTimeout)
	defer cancel()
	var response QuotaHistoryResponse
	err := s.store.WithModelPriceSnapshot(func() error {
		var innerErr error
		response, innerErr = s.quotaHistory(queryCtx, req)
		return innerErr
	})
	return response, err
}

func (s *Service) quotaHistory(ctx context.Context, req QuotaHistoryRequest) (QuotaHistoryResponse, error) {
	nowMS := time.Now().UnixMilli()
	provider := normalizeQuotaHistoryProvider(req.Provider, req.Account.AuthProviderSnapshot)
	if req.Account.AuthProviderSnapshot == "" && provider != "" {
		req.Account.AuthProviderSnapshot = provider
	}

	limit := req.Limit
	if limit <= 0 {
		limit = defaultQuotaHistoryPageLimit
	}
	if limit > maxQuotaHistoryPageLimit {
		return QuotaHistoryResponse{}, fmt.Errorf("%w: limit must be less than or equal to %d", ErrInvalidQuotaHistoryInput, maxQuotaHistoryPageLimit)
	}

	cursor, err := decodeQuotaHistoryCursor(req.Cursor)
	if err != nil {
		return QuotaHistoryResponse{}, err
	}

	var fromMS, toMS int64
	if cursor != nil {
		fromMS = cursor.FromMS
		toMS = cursor.ToMS
	} else {
		fromMS, toMS, err = resolveQuotaHistoryRange(req, nowMS)
		if err != nil {
			return QuotaHistoryResponse{}, err
		}
	}

	accountKey, resolvedAccount, accountScopes, lineageScope, err := s.resolveQuotaHistoryAccountKeys(ctx, req.Account, provider)
	if err != nil {
		return QuotaHistoryResponse{}, err
	}

	resp := QuotaHistoryResponse{
		GeneratedAtMS:   nowMS,
		AccountKey:      accountKey,
		Provider:        provider,
		FromMS:          fromMS,
		ToMS:            toMS,
		ScopeDisclaimer: quotaScopeDisclaimerInstance,
		Windows:         []QuotaHistoryWindowItem{},
		Cycles:          []QuotaHistoryCycleItem{},
	}

	// Fail closed when physical identity verification rejected an ambiguous/conflicting target.
	if len(accountScopes) == 0 {
		return resp, nil
	}

	windowRecs, err := s.store.QuotaSnapshots.ListHistoryWindows(ctx, accountScopes, provider)
	if err != nil {
		return QuotaHistoryResponse{}, err
	}
	if len(windowRecs) == 0 && provider != "" {
		windowRecs, err = s.store.QuotaSnapshots.ListHistoryWindows(ctx, accountScopes, "")
		if err != nil {
			return QuotaHistoryResponse{}, err
		}
	}

	windows := make([]QuotaHistoryWindowItem, 0, len(windowRecs))
	for _, rec := range windowRecs {
		acts := make([]QuotaHistoryActivationItem, 0, len(rec.Activations))
		for _, a := range rec.Activations {
			acts = append(acts, QuotaHistoryActivationItem{
				ID:              a.ID,
				Generation:      a.Generation,
				Status:          a.Status,
				ActivatedAtMS:   a.ActivatedAtMS,
				DeactivatedAtMS: a.DeactivatedAt,
				CycleCount:      a.CycleCount,
			})
		}
		winModels := unmarshalQuotaModelIDs(rec.ModelIDsJSON)
		winScopeKind := rec.ModelScopeKind
		winScopeKey := rec.ModelScopeKey
		if strings.EqualFold(strings.TrimSpace(rec.Provider), "codex") {
			derived := codexquota.ResolveProviderWindowScope(
				rec.ProviderWindowID,
				rec.WindowKind,
				codexquota.ScopeFromFields(rec.ModelScopeKind, rec.ModelScopeKey, winModels),
			)
			canonicalWinID := codexquota.CanonicalProviderWindowID(rec.ProviderWindowID, rec.WindowKind)
			if derived.Kind == "all" && codexquota.IsMainProviderWindowID(canonicalWinID) {
				winScopeKind = codexquota.MainScope().Kind
				winScopeKey = codexquota.MainScope().Key
			}
		}
		windows = append(windows, QuotaHistoryWindowItem{
			LogicalWindowID:  rec.ID,
			Provider:         rec.Provider,
			ProviderWindowID: rec.ProviderWindowID,
			WindowLabel:      rec.WindowLabel,
			WindowKind:       rec.WindowKind,
			WindowMode:       rec.WindowMode,
			ModelScopeKind:   winScopeKind,
			ModelScopeKey:    winScopeKey,
			ModelIDs:         winModels,
			Availability:     rec.Availability,
			Generation:       rec.Generation,
			FirstSeenAtMS:    rec.FirstSeenAtMS,
			LastSeenAtMS:     rec.LastSeenAtMS,
			Activations:      acts,
		})
	}

	selectedWindowID, selectedActivationID := resolveSelectedQuotaWindow(windows, req)
	resolvedProvider := provider
	if resolvedProvider == "" && len(windows) > 0 {
		resolvedProvider = windows[0].Provider
	}

	resp.Provider = resolvedProvider
	resp.SelectedWindowID = selectedWindowID
	resp.SelectedActivationID = selectedActivationID
	resp.Windows = windows

	if len(windows) == 0 || selectedWindowID == 0 {
		return resp, nil
	}

	pageQuery := quotasnapshotrepo.HistoryCyclesQuery{
		AccountScopes: accountScopes,
		Provider:      resolvedProvider,
		WindowID:      selectedWindowID,
		ActivationID:  selectedActivationID,
		FromMS:        &fromMS,
		ToMS:          &toMS,
		NowMS:         nowMS,
		Limit:         limit,
	}
	if cursor != nil {
		pageQuery.PinnedCycleIDs = cursor.RemainingIDs
	}

	page, err := s.store.QuotaSnapshots.ListHistoryCycles(ctx, pageQuery)
	if err != nil {
		return QuotaHistoryResponse{}, err
	}

	allCycles := make([]quotasnapshotrepo.HistoryCycleRecord, 0, len(page.Cycles)+len(page.AdjacentByCycleID))
	cyclePosByID := make(map[int64]int, len(page.Cycles)+len(page.AdjacentByCycleID))
	appendUniqueCycle := func(rec quotasnapshotrepo.HistoryCycleRecord) int {
		if idx, ok := cyclePosByID[rec.Cycle.ID]; ok {
			return idx
		}
		idx := len(allCycles)
		cyclePosByID[rec.Cycle.ID] = idx
		allCycles = append(allCycles, rec)
		return idx
	}
	for _, rec := range page.Cycles {
		appendUniqueCycle(rec)
	}
	for _, adj := range page.AdjacentByCycleID {
		appendUniqueCycle(adj)
	}

	prices, err := s.store.LoadModelPrices(ctx)
	if err != nil {
		return QuotaHistoryResponse{}, err
	}
	resp.PricingUnavailable = len(prices) == 0

	usageByCycleID, scopeStatusByCycleID, unmatchedByCycleID, err := s.loadQuotaHistoryCycleUsage(
		ctx,
		allCycles,
		resolvedAccount,
		accountKey,
		lineageScope,
		nowMS,
		prices,
	)
	if err != nil {
		return QuotaHistoryResponse{}, err
	}

	items := make([]QuotaHistoryCycleItem, 0, len(page.Cycles))
	for _, rec := range page.Cycles {
		effEnd := effectiveCycleEndMS(rec, nowMS)
		var observedDrop *float64
		if !rec.SpansDisjointEras {
			observedDrop = computeObservedCycleDrop(rec.FirstRemainingPercent, rec.LastRemainingPercent)
		}
		isAncestorCycle := strings.TrimSpace(rec.AccountKey) != "" && strings.TrimSpace(rec.AccountKey) != strings.TrimSpace(accountKey)
		hasLineageOverlap := isAncestorCycle || cycleHasLineageOverlap(lineageScope, rec.Cycle.ActualStartMS, effEnd)
		effectiveCycleScope := modelScopeFromCycle(rec)
		cycleScopeKind := rec.ModelScopeKind
		cycleScopeKey := rec.ModelScopeKey
		if effectiveCycleScope.Complete && codexquota.IsMainScope(effectiveCycleScope.Kind, effectiveCycleScope.Key) {
			cycleScopeKind = effectiveCycleScope.Kind
			cycleScopeKey = effectiveCycleScope.Key
		}
		item := QuotaHistoryCycleItem{
			CycleID:               rec.Cycle.ID,
			LogicalWindowID:       rec.LogicalWindowID,
			ActivationID:          rec.Cycle.ActivationID,
			ActivationGeneration:  rec.ActivationGeneration,
			Provider:              rec.Provider,
			ProviderWindowID:      rec.ProviderWindowID,
			WindowLabel:           rec.WindowLabel,
			WindowKind:            rec.WindowKind,
			WindowMode:            rec.WindowMode,
			ModelScopeKind:        cycleScopeKind,
			ModelScopeKey:         cycleScopeKey,
			ModelIDs:              unmarshalQuotaModelIDs(rec.ModelIDsJSON),
			State:                 rec.Cycle.State,
			BoundaryAccuracy:      rec.Cycle.BoundaryAccuracy,
			EndReason:             rec.Cycle.EndReason,
			ScheduledStartMS:      rec.Cycle.ScheduledStartMS,
			ScheduledEndMS:        rec.Cycle.ScheduledEndMS,
			ActualStartMS:         rec.Cycle.ActualStartMS,
			ActualEndMS:           rec.Cycle.ActualEndMS,
			EffectiveEndMS:        effEnd,
		DurationSeconds:       rec.Cycle.DurationSeconds,
		SnapshotCount:         rec.SnapshotCount,
		SnapshotCountCapped:   rec.SnapshotCountCapped,
		FirstObservedAtMS:     rec.FirstObservedAtMS,
			LastObservedAtMS:      rec.LastObservedAtMS,
			FirstRemainingPercent: rec.FirstRemainingPercent,
			LastRemainingPercent:  rec.LastRemainingPercent,
			ObservedDropPP:        observedDrop,
			PlanType:              rec.PlanType,
			ScopeMatchStatus:      scopeStatusByCycleID[rec.Cycle.ID],
			UnmatchedRequests:     unmatchedByCycleID[rec.Cycle.ID],
			IsLineageAncestor:     isAncestorCycle,
			HasLineageOverlap:     hasLineageOverlap,
			Usage:                 usageByCycleID[rec.Cycle.ID],
		}
		if adj, ok := page.AdjacentByCycleID[rec.Cycle.ID]; ok {
			prevUsage := usageByCycleID[adj.Cycle.ID]
			var prevDrop *float64
			if !adj.SpansDisjointEras {
				prevDrop = computeObservedCycleDrop(adj.FirstRemainingPercent, adj.LastRemainingPercent)
			}
			cmp := &QuotaHistoryAdjacentComparison{
				PreviousCycleID:        adj.Cycle.ID,
				PreviousActualStartMS:  adj.Cycle.ActualStartMS,
				PreviousActualEndMS:    adj.Cycle.ActualEndMS,
				PreviousTotalTokens:    prevUsage.TotalTokens,
				PreviousTotalRequests:  prevUsage.Requests,
				PreviousObservedDropPP: prevDrop,
				TokensDelta:            item.Usage.TotalTokens - prevUsage.TotalTokens,
				RequestsDelta:          item.Usage.Requests - prevUsage.Requests,
			}
			if prevUsage.TotalTokens > 0 {
				r := float64(cmp.TokensDelta) / float64(prevUsage.TotalTokens)
				cmp.TokensDeltaRatio = &r
			}
			if observedDrop != nil && prevDrop != nil {
				d := *observedDrop - *prevDrop
				cmp.ObservedDropPPDelta = &d
			}
			item.AdjacentComparison = cmp
		}
		items = append(items, item)
	}
	resp.Cycles = items
	resp.CyclesTruncated = page.CyclesTruncated || (cursor != nil && cursor.Truncated)
	if page.HasMore && len(page.RemainingCycleIDs) > 0 {
		encodedCursor, cursorTruncated, cursorErr := encodeQuotaHistoryCursor(fromMS, toMS, page.RemainingCycleIDs, resp.CyclesTruncated)
		if cursorErr != nil {
			return QuotaHistoryResponse{}, cursorErr
		}
		resp.NextCursor = encodedCursor
		resp.CyclesTruncated = resp.CyclesTruncated || cursorTruncated
	}
	resp.HasMore = resp.NextCursor != ""
	var detailCycle *quotasnapshotrepo.HistoryCycleRecord
	if req.DetailCycleID > 0 {
		for i := range page.Cycles {
			if page.Cycles[i].Cycle.ID == req.DetailCycleID {
				c := page.Cycles[i]
				detailCycle = &c
				break
			}
		}
		if detailCycle == nil {
			loaded, err := s.store.QuotaSnapshots.GetHistoryCycleByID(ctx, req.DetailCycleID, accountScopes, resolvedProvider, selectedWindowID, selectedActivationID, nowMS)
			if err != nil {
				return QuotaHistoryResponse{}, err
			}
			detailCycle = loaded
		}
	} else if len(page.Cycles) > 0 {
		c := page.Cycles[0]
		detailCycle = &c
	}

	if detailCycle != nil {
		detail, err := s.buildQuotaHistoryCycleDetail(
			ctx,
			*detailCycle,
			accountKey,
			resolvedAccount,
			accountScopes,
			lineageScope,
			nowMS,
			prices,
		)
		if err != nil {
			return QuotaHistoryResponse{}, err
		}
		resp.Detail = detail
	}

	return resp, nil
}

func normalizeQuotaHistoryProvider(reqProvider, accountProvider string) string {
	raw := strings.TrimSpace(reqProvider)
	if raw == "" {
		raw = strings.TrimSpace(accountProvider)
	}
	raw = strings.ToLower(strings.ReplaceAll(raw, "_", "-"))
	switch raw {
	case "x-ai", "grok":
		return "xai"
	default:
		return raw
	}
}

func resolveQuotaHistoryRange(req QuotaHistoryRequest, nowMS int64) (int64, int64, error) {
	if req.FromMS > 0 || req.ToMS > 0 {
		if req.FromMS <= 0 || req.ToMS <= 0 || req.FromMS >= req.ToMS {
			return 0, 0, fmt.Errorf("%w: from_ms and to_ms must be positive and from_ms must be less than to_ms", ErrInvalidQuotaHistoryInput)
		}
		maxSpanMS := int64(maxQuotaHistoryDays) * 24 * int64(time.Hour/time.Millisecond)
		if req.ToMS-req.FromMS > maxSpanMS {
			return 0, 0, fmt.Errorf("%w: time range must not exceed %d days", ErrInvalidQuotaHistoryInput, maxQuotaHistoryDays)
		}
		return req.FromMS, req.ToMS, nil
	}
	days := req.Days
	if days <= 0 {
		days = defaultQuotaHistoryDays
	}
	if days > maxQuotaHistoryDays {
		return 0, 0, fmt.Errorf("%w: days must be less than or equal to %d", ErrInvalidQuotaHistoryInput, maxQuotaHistoryDays)
	}
	toMS := nowMS
	fromMS := toMS - int64(days)*24*int64(time.Hour/time.Millisecond)
	return fromMS, toMS, nil
}

// isPhysicalOnlyAccountKey reports whether key identifies only a physical file/index
// (rather than embedding a provider-stable member/project/account discriminator).
func isPhysicalOnlyAccountKey(key string) bool {
	return strings.Contains(key, ":file:") ||
		strings.Contains(key, ":file-index:") ||
		strings.Contains(key, ":auth-index:") ||
		strings.Contains(key, ":codex-account:")
}

func buildHistoryAccountScopes(
	canonicalKey string,
	lineageScope credentiallineage.CredentialHistoryScope,
) []quotasnapshotrepo.HistoryAccountScope {
	scopes := make([]quotasnapshotrepo.HistoryAccountScope, 0, 1+len(lineageScope.Ancestors))
	if trimmed := strings.TrimSpace(canonicalKey); trimmed != "" {
		scopes = append(scopes, quotasnapshotrepo.HistoryAccountScope{AccountKey: trimmed})
	}
	for _, anc := range lineageScope.Ancestors {
		if anc.ExactProvider != "" {
			// History-only ExactProvider lineage links bind raw usage events by exact
			// physical provenance; quota snapshots do not carry equivalent provenance.
			continue
		}
		ancKey, ok := anc.AccountKey()
		if !ok || strings.TrimSpace(ancKey) == "" || strings.TrimSpace(ancKey) == strings.TrimSpace(canonicalKey) {
			continue
		}
		scopes = append(scopes, quotasnapshotrepo.HistoryAccountScope{
			AccountKey:   strings.TrimSpace(ancKey),
			ValidFromMS:  anc.ValidFromMS,
			ValidUntilMS: anc.ValidUntilMS,
		})
	}
	return scopes
}

// filterLineageScopeByIdentity drops lineage ancestors whenever the graph was ambiguous
// or an ancestor carries explicit identity evidence conflicting with the verified target.
func filterLineageScopeByIdentity(
	scope credentiallineage.CredentialHistoryScope,
	acc QuotaHistoryAccountTarget,
) credentiallineage.CredentialHistoryScope {
	if scope.Ambiguous || len(scope.Ancestors) == 0 {
		scope.Ancestors = nil
		return scope
	}
	wantAccountID := strings.TrimSpace(acc.AuthAccountIDSnapshot)
	wantProjectID := strings.TrimSpace(acc.AuthProjectIDSnapshot)
	wantAccount := strings.TrimSpace(acc.AccountSnapshot)

	filtered := make([]credentiallineage.ScopeLocator, 0, len(scope.Ancestors))
	for _, anc := range scope.Ancestors {
		if wantAccountID != "" && strings.TrimSpace(anc.AccountIDSnapshot) != "" &&
			!strings.EqualFold(wantAccountID, strings.TrimSpace(anc.AccountIDSnapshot)) {
			continue
		}
		if wantProjectID != "" && strings.TrimSpace(anc.ProjectIDSnapshot) != "" &&
			!strings.EqualFold(wantProjectID, strings.TrimSpace(anc.ProjectIDSnapshot)) {
			continue
		}
		if wantAccount != "" && strings.TrimSpace(anc.AccountSnapshot) != "" &&
			!strings.EqualFold(wantAccount, strings.TrimSpace(anc.AccountSnapshot)) {
			continue
		}
		filtered = append(filtered, anc)
	}
	scope.Ancestors = filtered
	return scope
}

func (s *Service) resolveQuotaHistoryAccountKeys(
	ctx context.Context,
	account QuotaHistoryAccountTarget,
	provider string,
) (string, QuotaHistoryAccountTarget, []quotasnapshotrepo.HistoryAccountScope, credentiallineage.CredentialHistoryScope, error) {
	resolvedAccount := account
	resolvedAccount.AuthProviderSnapshot = provider
	target := AccountWindowUsageTarget{
		AccountSnapshot:       resolvedAccount.AccountSnapshot,
		AuthLabelSnapshot:     resolvedAccount.AuthLabelSnapshot,
		AuthFileSnapshot:      resolvedAccount.AuthFileSnapshot,
		AuthProviderSnapshot:  provider,
		AuthAccountIDSnapshot: resolvedAccount.AuthAccountIDSnapshot,
		AuthProjectIDSnapshot: resolvedAccount.AuthProjectIDSnapshot,
		AuthIndex:             resolvedAccount.AuthIndex,
		Source:                resolvedAccount.Source,
	}
	if !AccountWindowUsageTargetHasCredentialIdentity(target) {
		return "", QuotaHistoryAccountTarget{}, nil, credentiallineage.CredentialHistoryScope{}, fmt.Errorf("%w: account credential identity is required", ErrInvalidQuotaHistoryInput)
	}
	canonicalKey, valid := accountWindowUsageTargetKey(target)
	if !valid {
		return "", QuotaHistoryAccountTarget{}, nil, credentiallineage.CredentialHistoryScope{}, fmt.Errorf("%w: account credential identity is required", ErrInvalidQuotaHistoryInput)
	}

	// Whenever canonicalKey is only a physical file/index key (including weak Codex requests
	// or a workspace ID without a stable member email), validate against usage_events BEFORE
	// trusting any direct physical-key window or resolving lineage so reused files fail closed.
	if isPhysicalOnlyAccountKey(canonicalKey) {
		verifiedKey, enriched, admitted, verifyErr := s.verifyAndResolvePhysicalAccountKey(ctx, resolvedAccount, provider, canonicalKey)
		if verifyErr != nil {
			return "", QuotaHistoryAccountTarget{}, nil, credentiallineage.CredentialHistoryScope{}, verifyErr
		}
		if !admitted {
			return canonicalKey, resolvedAccount, nil, credentiallineage.CredentialHistoryScope{}, nil
		}
		canonicalKey = verifiedKey
		resolvedAccount = enriched
	}

	lineageTargetObj := lineageTarget(usageidentity.Fields{
		AuthProviderSnapshot:  provider,
		AuthIndex:             resolvedAccount.AuthIndex,
		AccountSnapshot:       resolvedAccount.AccountSnapshot,
		AuthAccountIDSnapshot: resolvedAccount.AuthAccountIDSnapshot,
		AuthProjectIDSnapshot: resolvedAccount.AuthProjectIDSnapshot,
	}, resolvedAccount.AuthFileSnapshot)
	scopes, err := s.resolveAccountLineageScopes(ctx, []credentiallineage.ScopeTarget{lineageTargetObj})
	if err != nil {
		return "", QuotaHistoryAccountTarget{}, nil, credentiallineage.CredentialHistoryScope{}, err
	}
	var lineageScope credentiallineage.CredentialHistoryScope
	if len(scopes) > 0 {
		lineageScope = filterLineageScopeByIdentity(scopes[0], resolvedAccount)
	}
	accountScopes := buildHistoryAccountScopes(canonicalKey, lineageScope)
	return canonicalKey, resolvedAccount, accountScopes, lineageScope, nil
}

// verifyAndResolvePhysicalAccountKey validates a physical-key target against indexed
// usage_events BEFORE admitting any physical-key windows or lineage.
//   - Fails closed (admitted=false) on any conflicting workspace/project/account evidence
//     or multi-account reuse of the physical file/index.
//   - Promotes an unambiguous single strong identity (matching all caller hints) into
//     the canonical key + enriched account fields so list & detail stay aligned.
//   - Keeps the physical key only when no conflicting identity exists and caller did not
//     pass an unverified Codex workspace ID without member evidence.
func (s *Service) verifyAndResolvePhysicalAccountKey(
	ctx context.Context,
	account QuotaHistoryAccountTarget,
	provider string,
	physicalKey string,
) (string, QuotaHistoryAccountTarget, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", QuotaHistoryAccountTarget{}, false, err
	}
	db := s.store.SQLDB()
	if db == nil {
		return "", QuotaHistoryAccountTarget{}, false, errors.New("quota history database unavailable")
	}
	authFile := strings.TrimSpace(account.AuthFileSnapshot)
	if authFile == "" {
		src := strings.TrimSpace(account.Source)
		if src != "" && src != strings.TrimSpace(account.AccountSnapshot) && src != strings.TrimSpace(account.AuthLabelSnapshot) {
			authFile = src
		}
	}
	authIndex := strings.TrimSpace(account.AuthIndex)
	wantAccountID := strings.TrimSpace(account.AuthAccountIDSnapshot)
	if authFile == "" && authIndex == "" {
		if wantAccountID != "" && strings.EqualFold(provider, "codex") {
			// Workspace-only Codex target without file/index must still be verified against
			// usage_events and cannot silently claim an unverified physical/workspace key.
		} else {
			return "", QuotaHistoryAccountTarget{}, false, nil
		}
	}

	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return "", QuotaHistoryAccountTarget{}, false, fmt.Errorf("begin physical account verification: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	keyExpr := usageidentity.SQLAccountKeyExpression("e")
	selectCols := `
		` + keyExpr + `,
		coalesce(trim(e.auth_account_id_snapshot), ''),
		coalesce(trim(e.auth_project_id_snapshot), ''),
		coalesce(trim(e.account_snapshot), ''),
		coalesce(trim(e.auth_index), ''),
		coalesce(trim(e.auth_provider_snapshot), '')`

	var query string
	args := make([]any, 0, 8)
	if authFile != "" {
		extraWhere := make([]string, 0, 2)
		extraArgs := make([]any, 0, 2)
		if authIndex != "" {
			extraWhere = append(extraWhere, `e.auth_index collate nocase = ?`)
			extraArgs = append(extraArgs, authIndex)
		}
		if provider != "" {
			extraWhere = append(extraWhere, `lower(replace(trim(coalesce(nullif(e.auth_provider_snapshot, ''), e.provider)), '_', '-')) = ?`)
			extraArgs = append(extraArgs, provider)
		}
		extraSQL := ""
		if len(extraWhere) > 0 {
			extraSQL = " and " + strings.Join(extraWhere, " and ")
		}
		// Split auth_file_snapshot and legacy trimmed source lookups into UNION branches
		// so SQLite uses idx_usage_events_latest_request_auth_file and
		// idx_usage_events_legacy_source_trimmed while preserving trimmed legacy matching.
		query = `select` + selectCols + `
		from usage_events e
		where e.auth_file_snapshot collate nocase = ?` + extraSQL + `
		union
		select` + selectCols + `
		from usage_events e
		where trim(e.source) collate nocase = ?
			and coalesce(trim(e.auth_file_snapshot), '') = ''
			and coalesce(trim(e.source), '') <> ''
			and trim(coalesce(e.source, '')) != trim(coalesce(e.account_snapshot, ''))
			and trim(coalesce(e.source, '')) != trim(coalesce(e.auth_label_snapshot, ''))` + extraSQL
		args = append(args, authFile)
		args = append(args, extraArgs...)
		args = append(args, authFile)
		args = append(args, extraArgs...)
	} else {
		where := make([]string, 0, 3)
		if authIndex != "" {
			where = append(where, `e.auth_index = ?`)
			args = append(args, authIndex)
		} else {
			where = append(where, `coalesce(trim(e.auth_account_id_snapshot), '') <> ''`, `e.auth_account_id_snapshot collate nocase = ?`)
			args = append(args, wantAccountID)
		}
		if provider != "" {
			where = append(where, `lower(replace(trim(coalesce(nullif(e.auth_provider_snapshot, ''), e.provider)), '_', '-')) = ?`)
			args = append(args, provider)
		}
		query = `select distinct` + selectCols + `
		from usage_events e
		where ` + strings.Join(where, " and ")
	}

	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return "", QuotaHistoryAccountTarget{}, false, fmt.Errorf("query physical account verification: %w", err)
	}
	defer rows.Close()

	type candidateIdentity struct {
		accountKey   string
		accountID    string
		projectID    string
		accountSnap  string
		authIndex    string
		authProvider string
	}

	wantProjectID := strings.TrimSpace(account.AuthProjectIDSnapshot)
	wantAccountSnap := strings.TrimSpace(account.AccountSnapshot)

	strongByKey := make(map[string]candidateIdentity)
	weakKeys := make(map[string]candidateIdentity)
	observedRows := 0
	distinctWorkspaces := make(map[string]struct{})
	distinctProjects := make(map[string]struct{})
	distinctAccounts := make(map[string]struct{})

	admitRow := func(c candidateIdentity) bool {
		observedRows++
		c.accountKey = strings.TrimSpace(c.accountKey)
		if c.accountID != "" {
			distinctWorkspaces[strings.ToLower(c.accountID)] = struct{}{}
			if len(distinctWorkspaces) > 1 {
				return false
			}
		}
		if c.projectID != "" {
			distinctProjects[strings.ToLower(c.projectID)] = struct{}{}
			if len(distinctProjects) > 1 {
				return false
			}
		}
		if c.accountSnap != "" {
			distinctAccounts[strings.ToLower(c.accountSnap)] = struct{}{}
			if len(distinctAccounts) > 1 {
				return false
			}
		}
		// Reject any evidence conflicting with caller-supplied discriminators.
		if wantAccountID != "" && c.accountID != "" && !strings.EqualFold(wantAccountID, c.accountID) {
			return false
		}
		if wantProjectID != "" && c.projectID != "" && !strings.EqualFold(wantProjectID, c.projectID) {
			return false
		}
		if wantAccountSnap != "" && c.accountSnap != "" && !strings.EqualFold(wantAccountSnap, c.accountSnap) {
			return false
		}
		if c.accountKey == "" {
			return true
		}
		if strings.Contains(c.accountKey, ":codex-account:") {
			return false
		}
		if !isPhysicalOnlyAccountKey(c.accountKey) {
			if existing, ok := strongByKey[c.accountKey]; ok {
				if existing.accountID != c.accountID || existing.projectID != c.projectID {
					return false
				}
			} else {
				strongByKey[c.accountKey] = c
				if len(strongByKey) > 1 {
					return false
				}
			}
		} else {
			weakKeys[c.accountKey] = c
		}
		return true
	}

	for rows.Next() {
		var c candidateIdentity
		if scanErr := rows.Scan(
			&c.accountKey,
			&c.accountID,
			&c.projectID,
			&c.accountSnap,
			&c.authIndex,
			&c.authProvider,
		); scanErr != nil {
			return "", QuotaHistoryAccountTarget{}, false, fmt.Errorf("scan physical account verification: %w", scanErr)
		}
		if !admitRow(c) {
			return "", QuotaHistoryAccountTarget{}, false, nil
		}
	}
	if err := rows.Err(); err != nil {
		return "", QuotaHistoryAccountTarget{}, false, fmt.Errorf("iterate physical account verification: %w", err)
	}
	rows.Close()

	retainedEvidenceExists, err := hasRetainedEvidenceTable(ctx, tx)
	if err != nil {
		return "", QuotaHistoryAccountTarget{}, false, fmt.Errorf("check retained identity evidence table: %w", err)
	}
	// Also inspect retained identity evidence that survives raw usage_events archive deletion.
	if retainedEvidenceExists {
		evWhere := make([]string, 0, 4)
		evArgs := make([]any, 0, 4)
		if authFile != "" {
			evWhere = append(evWhere, `ev.physical_file = ? collate nocase`)
			evArgs = append(evArgs, authFile)
			if authIndex != "" {
				evWhere = append(evWhere, `ev.auth_index = ? collate nocase`)
				evArgs = append(evArgs, authIndex)
			}
		} else if authIndex != "" {
			evWhere = append(evWhere, `ev.auth_index = ? collate nocase`)
			evArgs = append(evArgs, authIndex)
		} else if wantAccountID != "" {
			evWhere = append(evWhere, `ev.auth_account_id_snapshot = ? collate nocase`)
			evArgs = append(evArgs, wantAccountID)
		}
		if provider != "" {
			evWhere = append(evWhere, `lower(replace(trim(coalesce(nullif(ev.auth_provider_snapshot, ''), ev.provider)), '_', '-')) = ?`)
			evArgs = append(evArgs, provider)
		}
		if len(evWhere) > 0 {
			evRows, evErr := tx.QueryContext(ctx, `select distinct
				coalesce(trim(ev.physical_file), ''),
				coalesce(trim(ev.auth_index), ''),
				coalesce(trim(ev.provider), ''),
				coalesce(trim(ev.auth_provider_snapshot), ''),
				coalesce(trim(ev.auth_account_id_snapshot), ''),
				coalesce(trim(ev.auth_project_id_snapshot), ''),
				coalesce(trim(ev.account_snapshot), '')
			from `+usageevent.CodexLegacyIdentityEvidenceTable+` ev
			where `+strings.Join(evWhere, " and "), evArgs...)
			if evErr != nil {
				return "", QuotaHistoryAccountTarget{}, false, fmt.Errorf("query retained identity evidence: %w", evErr)
			}
			for evRows.Next() {
				var evFile, evIndex, evProvider, evAuthProvider, evAccountID, evProjectID, evAccountSnap string
				if scanErr := evRows.Scan(&evFile, &evIndex, &evProvider, &evAuthProvider, &evAccountID, &evProjectID, &evAccountSnap); scanErr != nil {
					evRows.Close()
					return "", QuotaHistoryAccountTarget{}, false, fmt.Errorf("scan retained identity evidence: %w", scanErr)
				}
				evKey, _ := usageidentity.AccountKey(usageidentity.Fields{
					AuthFileSnapshot:      evFile,
					AuthIndex:             evIndex,
					AuthProviderSnapshot:  firstNonEmptyTrimmed(evAuthProvider, evProvider),
					AuthAccountIDSnapshot: evAccountID,
					AuthProjectIDSnapshot: evProjectID,
					AccountSnapshot:       evAccountSnap,
				})
				if !admitRow(candidateIdentity{
					accountKey:   evKey,
					accountID:    evAccountID,
					projectID:    evProjectID,
					accountSnap:  evAccountSnap,
					authIndex:    evIndex,
					authProvider: firstNonEmptyTrimmed(evAuthProvider, evProvider),
				}) {
					evRows.Close()
					return "", QuotaHistoryAccountTarget{}, false, nil
				}
			}
			if err := evRows.Err(); err != nil {
				evRows.Close()
				return "", QuotaHistoryAccountTarget{}, false, fmt.Errorf("iterate retained identity evidence: %w", err)
			}
			evRows.Close()
		}
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", QuotaHistoryAccountTarget{}, false, ctxErr
	}

	// Multiple distinct workspaces, projects, or accounts on the same physical file/index
	// always mean the physical file/index was reused -> fail closed!
	if len(distinctWorkspaces) > 1 || len(distinctProjects) > 1 || len(distinctAccounts) > 1 {
		return "", QuotaHistoryAccountTarget{}, false, nil
	}

	rawArchivedOrPruned, err := hasDeletedOrPrunedRawUsageEvents(ctx, tx)
	if err != nil {
		return "", QuotaHistoryAccountTarget{}, false, fmt.Errorf("check raw retention state: %w", err)
	}
	if rawArchivedOrPruned {
		// Retained identity evidence (usage_codex_legacy_identity_evidence_v1) only captures
		// rows carrying BOTH a physical file and a non-empty auth_index. Once any raw events
		// have been archived or pruned, a file-only or index-only locator cannot rule out an
		// archived conflicting account even if one surviving row remains live -> fail closed!
		if authFile == "" || authIndex == "" || !retainedEvidenceExists {
			return "", QuotaHistoryAccountTarget{}, false, nil
		}
	}

	// No raw or retained identity evidence exists for this physical file/index.
	if observedRows == 0 {
		// An explicit workspace ID without a member email cannot safely claim an unverified
		// physical-key window because another workspace may have written it before member tracking.
		if wantAccountID != "" && wantAccountSnap == "" && strings.EqualFold(provider, "codex") {
			return "", QuotaHistoryAccountTarget{}, false, nil
		}
		// If raw events have been archived/pruned, absence of raw rows does not prove
		// unambiguous ownership of a physical-key window -> fail closed!
		if rawArchivedOrPruned {
			return "", QuotaHistoryAccountTarget{}, false, nil
		}
		return physicalKey, account, true, nil
	}
	var chosen candidateIdentity
	switch len(strongByKey) {
	case 0:
		if len(weakKeys) != 1 {
			return "", QuotaHistoryAccountTarget{}, false, nil
		}
		// Explicit workspace ID on Codex with only unattributed physical events -> fail closed.
		if wantAccountID != "" && strings.EqualFold(provider, "codex") && len(distinctWorkspaces) == 0 {
			return "", QuotaHistoryAccountTarget{}, false, nil
		}
		for _, c := range weakKeys {
			chosen = c
		}
	case 1:
		for _, c := range strongByKey {
			chosen = c
		}
		if len(weakKeys) > 0 {
			checkFields := usageidentity.Fields{
				AuthFileSnapshot:      authFile,
				AuthIndex:             firstNonEmptyTrimmed(authIndex, chosen.authIndex),
				AuthProviderSnapshot:  firstNonEmptyTrimmed(provider, chosen.authProvider),
				AuthAccountIDSnapshot: chosen.accountID,
				AuthProjectIDSnapshot: chosen.projectID,
				AccountSnapshot:       firstNonEmptyTrimmed(wantAccountSnap, chosen.accountSnap),
				AuthLabelSnapshot:     account.AuthLabelSnapshot,
				Source:                account.Source,
			}
			legacyKey, allowed, legacyErr := usageevent.ResolveCodexLegacyAccountKey(ctx, tx, checkFields)
			if legacyErr != nil {
				if isMissingOptionalTableErr(legacyErr, "usage_monitoring_rollup_state") {
					return "", QuotaHistoryAccountTarget{}, false, nil
				}
				return "", QuotaHistoryAccountTarget{}, false, fmt.Errorf("resolve codex legacy account key: %w", legacyErr)
			}
			if !allowed {
				return "", QuotaHistoryAccountTarget{}, false, nil
			}
			for wk := range weakKeys {
				if wk != legacyKey {
					return "", QuotaHistoryAccountTarget{}, false, nil
				}
			}
		}
	default:
		return "", QuotaHistoryAccountTarget{}, false, nil
	}

	enriched := account
	if chosen.accountID != "" {
		enriched.AuthAccountIDSnapshot = chosen.accountID
	}
	if chosen.projectID != "" {
		enriched.AuthProjectIDSnapshot = chosen.projectID
	}
	if strings.TrimSpace(enriched.AccountSnapshot) == "" && chosen.accountSnap != "" {
		enriched.AccountSnapshot = chosen.accountSnap
	}
	if strings.TrimSpace(enriched.AuthIndex) == "" && chosen.authIndex != "" {
		enriched.AuthIndex = chosen.authIndex
	}
	if strings.TrimSpace(enriched.AuthProviderSnapshot) == "" && chosen.authProvider != "" {
		enriched.AuthProviderSnapshot = chosen.authProvider
	}
	return chosen.accountKey, enriched, true, nil
}

func firstNonEmptyTrimmed(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func resolveSelectedQuotaWindow(windows []QuotaHistoryWindowItem, req QuotaHistoryRequest) (int64, int64) {
	if len(windows) == 0 {
		return 0, 0
	}
	explicitLogical := req.LogicalWindowID > 0
	wantWin := strings.ToLower(strings.TrimSpace(req.ProviderWindowID))
	wantScope := strings.ToLower(strings.TrimSpace(req.ModelScopeKey))
	explicitProviderWindow := wantWin != ""

	var chosen *QuotaHistoryWindowItem
	if explicitLogical {
		for i := range windows {
			if windows[i].LogicalWindowID == req.LogicalWindowID {
				chosen = &windows[i]
				break
			}
		}
		if chosen == nil {
			return 0, 0
		}
	} else if explicitProviderWindow {
		// Exact or canonical provider window ID match first.
		matchWindowID := func(win QuotaHistoryWindowItem, targetID string) bool {
			raw := strings.ToLower(strings.TrimSpace(win.ProviderWindowID))
			if raw == targetID {
				return true
			}
			if strings.EqualFold(strings.TrimSpace(win.Provider), "codex") {
				return codexquota.CanonicalProviderWindowID(win.ProviderWindowID, win.WindowKind) ==
					codexquota.CanonicalProviderWindowID(targetID)
			}
			return false
		}
		for i := range windows {
			if !matchWindowID(windows[i], wantWin) {
				continue
			}
			if wantScope != "" && strings.ToLower(strings.TrimSpace(windows[i].ModelScopeKey)) != wantScope {
				continue
			}
			chosen = &windows[i]
			break
		}
		// Compatible legacy Codex Main equivalence: Accounts displays legacy `all` Codex Main
		// cards with scope hint `codex_main` (and canonical `five-hour`/`weekly` IDs), while
		// older stored windows may carry model_scope_kind='all', empty model_scope_key, or
		// legacy `primary`/`secondary` provider_window_id.
		if chosen == nil && wantScope == codexquota.MainScopeKey {
			for i := range windows {
				if !strings.EqualFold(strings.TrimSpace(windows[i].Provider), "codex") {
					continue
				}
				if !matchWindowID(windows[i], wantWin) {
					continue
				}
				derived := codexquota.ResolveProviderWindowScope(
					windows[i].ProviderWindowID,
					windows[i].WindowKind,
					codexquota.ScopeFromFields(windows[i].ModelScopeKind, windows[i].ModelScopeKey, windows[i].ModelIDs),
				)
				canonicalWinID := codexquota.CanonicalProviderWindowID(windows[i].ProviderWindowID, windows[i].WindowKind)
				if strings.EqualFold(strings.TrimSpace(derived.Key), codexquota.MainScopeKey) ||
					(derived.Kind == "all" && codexquota.IsMainProviderWindowID(canonicalWinID)) {
					chosen = &windows[i]
					break
				}
			}
		}
		if chosen == nil {
			return 0, 0
		}
	} else {
		for i := range windows {
			for _, a := range windows[i].Activations {
				if a.CycleCount > 0 {
					chosen = &windows[i]
					break
				}
			}
			if chosen != nil {
				break
			}
		}
		if chosen == nil {
			chosen = &windows[0]
		}
	}

	selectedActivationID := int64(0)
	if req.ActivationID > 0 {
		for _, a := range chosen.Activations {
			if a.ID == req.ActivationID {
				selectedActivationID = a.ID
				break
			}
		}
		if selectedActivationID == 0 {
			return 0, 0
		}
	}
	return chosen.LogicalWindowID, selectedActivationID
}

func effectiveCycleEndMS(rec quotasnapshotrepo.HistoryCycleRecord, nowMS int64) int64 {
	if rec.Cycle.ActualEndMS != nil {
		return *rec.Cycle.ActualEndMS
	}
	if rec.Cycle.ScheduledEndMS != nil && *rec.Cycle.ScheduledEndMS >= rec.Cycle.ActualStartMS {
		end := *rec.Cycle.ScheduledEndMS
		if nowMS < end {
			end = nowMS
		}
		if end < rec.Cycle.ActualStartMS {
			return rec.Cycle.ActualStartMS
		}
		return end
	}
	if nowMS < rec.Cycle.ActualStartMS {
		return rec.Cycle.ActualStartMS
	}
	return nowMS
}

func computeObservedCycleDrop(firstRem, lastRem *float64) *float64 {
	if firstRem == nil || lastRem == nil {
		return nil
	}
	drop := *firstRem - *lastRem
	if drop < -quotaPercentEpsilon {
		return nil
	}
	if drop < 0 {
		drop = 0
	}
	return &drop
}

// modelScopeFromCycle reconstructs the cycle's attribution scope.
// An invalid or unrecognized non-`all` scope (e.g. a `family`/`feature`/`models` row
// missing its key or model list) is strictly preserved as Complete=false rather than
// ever falling back to account-wide `{Kind: "all", Complete: true}`.
func modelScopeFromCycle(rec quotasnapshotrepo.HistoryCycleRecord) AccountWindowModelScope {
	models := unmarshalQuotaModelIDs(rec.ModelIDsJSON)
	rawKind := strings.ToLower(strings.TrimSpace(rec.ModelScopeKind))
	rawKey := strings.TrimSpace(rec.ModelScopeKey)

	derived := codexquota.ScopeFromFields(rec.ModelScopeKind, rec.ModelScopeKey, models)
	if strings.EqualFold(strings.TrimSpace(rec.Provider), "codex") {
		derived = codexquota.ResolveProviderWindowScope(rec.ProviderWindowID, rec.WindowKind, derived)
		canonicalWinID := codexquota.CanonicalProviderWindowID(rec.ProviderWindowID, rec.WindowKind)
		if derived.Kind == "all" && codexquota.IsMainProviderWindowID(canonicalWinID) {
			// Legacy Codex Main windows stored as `all` still represent Codex Main, not Spark;
			// normalize attribution to codex_main so Spark requests never inflate Main yield.
			derived = codexquota.MainScope()
		}
	}
	if !derived.Complete {
		return AccountWindowModelScope{
			Kind:     firstNonEmptyTrimmed(derived.Kind, rawKind, "unknown"),
			Key:      firstNonEmptyTrimmed(derived.Key, rawKey),
			Models:   derived.Models,
			Complete: false,
		}
	}
	raw := AccountWindowModelScope{
		Kind:     derived.Kind,
		Key:      derived.Key,
		Models:   derived.Models,
		Complete: true,
	}
	normalized := normalizeAccountWindowModelScope(raw, true, false)
	if normalized.Kind == "" {
		// Only a genuinely blank or explicit "all" scope maps to account-wide attribution.
		if (rawKind == "" || rawKind == "all") && rawKey == "" && len(models) == 0 && derived.Kind == "all" {
			return AccountWindowModelScope{Kind: "all", Complete: true}
		}
		return AccountWindowModelScope{
			Kind:     firstNonEmptyTrimmed(derived.Kind, rawKind, "unknown"),
			Key:      firstNonEmptyTrimmed(derived.Key, rawKey),
			Models:   derived.Models,
			Complete: false,
		}
	}
	normalized.Complete = true
	return normalized
}

func unmarshalQuotaModelIDs(raw string) []string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "[]" {
		return nil
	}
	var ids []string
	if err := json.Unmarshal([]byte(trimmed), &ids); err != nil || len(ids) == 0 {
		return nil
	}
	return ids
}

func buildCycleAccountWindowQueries(
	requestIndex int,
	fromMS, toMS int64,
	canonicalAccountKey string,
	account QuotaHistoryAccountTarget,
	provider string,
	lineageScope credentiallineage.CredentialHistoryScope,
) []store.AccountWindowUsageQuery {
	if fromMS >= toMS {
		return nil
	}
	queries := make([]store.AccountWindowUsageQuery, 0, 1+len(lineageScope.Ancestors))
	if trimmedKey := strings.TrimSpace(canonicalAccountKey); trimmedKey != "" {
		queries = append(queries, store.AccountWindowUsageQuery{
			RequestIndex:          requestIndex,
			FromMS:                fromMS,
			ToMS:                  toMS,
			AccountKey:            trimmedKey,
			Lineage:               false,
			AccountSnapshot:       account.AccountSnapshot,
			AuthLabelSnapshot:     account.AuthLabelSnapshot,
			AuthFileSnapshot:      account.AuthFileSnapshot,
			AuthProviderSnapshot:  firstNonEmptyTrimmed(account.AuthProviderSnapshot, provider),
			AuthAccountIDSnapshot: account.AuthAccountIDSnapshot,
			AuthProjectIDSnapshot: account.AuthProjectIDSnapshot,
			Source:                account.Source,
			AuthIndex:             account.AuthIndex,
		})
	}
	for _, anc := range lineageScope.Ancestors {
		ancFrom, ancTo, intersects := anc.IntersectsRange(fromMS, toMS)
		if !intersects {
			continue
		}
		if anc.ExactProvider != "" {
			if lineageScope.Ambiguous ||
				anc.LineageKey == "" ||
				anc.ValidFromMS == nil ||
				anc.ValidUntilMS == nil ||
				strings.TrimSpace(anc.FileName) == "" ||
				strings.TrimSpace(anc.AuthIndex) == "" {
				continue
			}
			loc := historyEvidenceScope(anc)
			queries = append(queries, store.AccountWindowUsageQuery{
				RequestIndex: requestIndex,
				FromMS:       ancFrom,
				ToMS:         ancTo,
				HistoryScope: &loc,
			})
			continue
		}
		ancKey, ok := anc.AccountKey()
		if !ok || strings.TrimSpace(ancKey) == "" || strings.TrimSpace(ancKey) == strings.TrimSpace(canonicalAccountKey) {
			continue
		}
		fields := anc.IdentityFields()
		queries = append(queries, store.AccountWindowUsageQuery{
			RequestIndex:          requestIndex,
			FromMS:                ancFrom,
			ToMS:                  ancTo,
			AccountKey:            strings.TrimSpace(ancKey),
			Lineage:               true,
			AuthFileSnapshot:      fields.AuthFileSnapshot,
			AuthIndex:             fields.AuthIndex,
			AuthProviderSnapshot:  firstNonEmptyTrimmed(fields.AuthProviderSnapshot, provider),
			AuthAccountIDSnapshot: fields.AuthAccountIDSnapshot,
			AuthProjectIDSnapshot: fields.AuthProjectIDSnapshot,
			AccountSnapshot:       fields.AccountSnapshot,
		})
	}
	return queries
}

func (s *Service) loadQuotaHistoryCycleUsage(
	ctx context.Context,
	cycles []quotasnapshotrepo.HistoryCycleRecord,
	account QuotaHistoryAccountTarget,
	canonicalAccountKey string,
	lineageScope credentiallineage.CredentialHistoryScope,
	nowMS int64,
	prices map[string]store.ModelPrice,
) (map[int64]QuotaYieldUsageBucket, map[int64]string, map[int64]int64, error) {
	usageByID := make(map[int64]QuotaYieldUsageBucket, len(cycles))
	scopeStatusByID := make(map[int64]string, len(cycles))
	unmatchedByID := make(map[int64]int64, len(cycles))
	if len(cycles) == 0 {
		return usageByID, scopeStatusByID, unmatchedByID, nil
	}

	queries := make([]store.AccountWindowUsageQuery, 0, len(cycles)*(1+len(lineageScope.Ancestors)))
	scopes := make([]AccountWindowModelScope, len(cycles))
	for idx, rec := range cycles {
		scopes[idx] = modelScopeFromCycle(rec)
		fromMS := rec.Cycle.ActualStartMS
		toMS := effectiveCycleEndMS(rec, nowMS)
		queries = append(queries, buildCycleAccountWindowQueries(
			idx,
			fromMS,
			toMS,
			canonicalAccountKey,
			account,
			rec.Provider,
			lineageScope,
		)...)
	}

	var stats []store.AccountWindowModelStat
	if len(queries) > 0 {
		var available bool
		var monErr error
		stats, _, available, monErr = s.store.UsageMonitoringAccountWindowStats(ctx, queries)
		if monErr != nil && !isMissingOptionalTableErr(
			monErr,
			"usage_monitoring_rollup_state",
			"usage_monitoring_event_projection_v1",
			"usage_monitoring_account_daily_rollups_v1",
		) {
			return nil, nil, nil, monErr
		}
		if !available || monErr != nil {
			var err error
			stats, err = s.store.AccountWindowModelStats(ctx, queries)
			if err != nil {
				return nil, nil, nil, err
			}
		}
	}

	type cycleAgg struct {
		requests          int64
		successCalls      int64
		failureCalls      int64
		totalTokens       int64
		pricedCalls       int64
		needsExactPricing bool
		costUSD           float64
	}
	aggs := make(map[int]*cycleAgg, len(cycles))
	for idx, rec := range cycles {
		status := "complete"
		if !scopes[idx].Complete {
			status = "unmatched"
		}
		scopeStatusByID[rec.Cycle.ID] = status
	}

	for _, row := range stats {
		if row.RequestIndex < 0 || row.RequestIndex >= len(cycles) {
			continue
		}
		cycleID := cycles[row.RequestIndex].Cycle.ID
		matched, unmatched := accountWindowStatMatchesScope(row, scopes[row.RequestIndex])
		if unmatched {
			unmatchedByID[cycleID] += row.Calls
		}
		if !matched {
			continue
		}
		agg := aggs[row.RequestIndex]
		if agg == nil {
			agg = &cycleAgg{}
			aggs[row.RequestIndex] = agg
		}
		agg.requests += row.Calls
		agg.successCalls += row.SuccessCalls
		agg.failureCalls += row.FailureCalls
		agg.totalTokens += row.TotalTokens
		cost, complete, cardMatched := pricing.CostCoverageForModelCandidatesWithServiceTier(
			[]string{row.BillingModel, row.Model},
			row.ServiceTier,
			pricing.ModelTokens{
				PricingModel:            row.PricingModel,
				ContextThresholdTokens:  row.ContextThresholdTokens,
				InputTokens:             row.InputTokens,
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
			},
			prices,
		)
		if complete {
			agg.pricedCalls += row.Calls
			agg.costUSD += cost
		} else if cardMatched {
			// A rate card matched this model but did not cover all aggregated components:
			// individual events may still be completely priced (or all unpriced), so defer
			// exact per-request pricing coverage to the shared per-event path below.
			agg.needsExactPricing = true
		}
	}

	for idx, rec := range cycles {
		if unmatchedByID[rec.Cycle.ID] > 0 && scopeStatusByID[rec.Cycle.ID] == "complete" {
			scopeStatusByID[rec.Cycle.ID] = "partial"
		}
		agg := aggs[idx]
		if agg == nil || agg.requests == 0 {
			usageByID[rec.Cycle.ID] = QuotaYieldUsageBucket{CostCoverage: "empty"}
			continue
		}
		if agg.needsExactPricing && scopes[idx].Complete {
			if err := ctx.Err(); err != nil {
				return nil, nil, nil, err
			}
			effEnd := effectiveCycleEndMS(rec, nowMS)
			exactEvents, truncated, exactErr := s.loadCycleDetailEvents(
				ctx,
				canonicalAccountKey,
				account,
				rec.Provider,
				lineageScope,
				rec.Cycle.ActualStartMS,
				effEnd,
				scopes[idx],
				prices,
				maxQuotaDetailCycleEvents,
			)
			if exactErr != nil {
				return nil, nil, nil, exactErr
			}
			if !truncated && int64(len(exactEvents)) == agg.requests {
				usageByID[rec.Cycle.ID] = buildUsageBucket(exactEvents)
				continue
			}
		}
		bucket := QuotaYieldUsageBucket{
			Requests:     agg.requests,
			SuccessCalls: agg.successCalls,
			FailureCalls: agg.failureCalls,
			TotalTokens:  agg.totalTokens,
			PricedCalls:  agg.pricedCalls,
		}
		switch {
		case agg.pricedCalls == agg.requests:
			c := agg.costUSD
			bucket.CostUSD = &c
			bucket.CostCoverage = "complete"
		case agg.pricedCalls > 0:
			bucket.CostCoverage = "partial"
		default:
			bucket.CostCoverage = "unavailable"
		}
		usageByID[rec.Cycle.ID] = bucket
	}
	return usageByID, scopeStatusByID, unmatchedByID, nil
}

func (s *Service) buildQuotaHistoryCycleDetail(
	ctx context.Context,
	cycle quotasnapshotrepo.HistoryCycleRecord,
	canonicalAccountKey string,
	account QuotaHistoryAccountTarget,
	accountScopes []quotasnapshotrepo.HistoryAccountScope,
	lineageScope credentiallineage.CredentialHistoryScope,
	nowMS int64,
	prices map[string]store.ModelPrice,
) (*QuotaHistoryCycleDetail, error) {
	effEndMS := effectiveCycleEndMS(cycle, nowMS)
	emptyCycle := effEndMS <= cycle.Cycle.ActualStartMS
	endCap := effEndMS
	allowedSnapRanges, denyAllSnaps := quotasnapshotrepo.ResolveObservedRangesForCycle(
		accountScopes,
		cycle.AccountKey,
		cycle.Cycle.ActualStartMS,
		&endCap,
		emptyCycle,
	)

	var snaps []model.AccountQuotaSnapshot
	var snapsTruncated bool
	if !denyAllSnaps {
		var err error
		snaps, snapsTruncated, err = s.store.QuotaSnapshots.ListCycleSnapshots(
			ctx,
			cycle.Cycle.ID,
			allowedSnapRanges,
			maxQuotaDetailCycleSnapshots,
		)
		if err != nil {
			return nil, err
		}
	}

	scope := modelScopeFromCycle(cycle)

	events, eventsTruncated, err := s.loadCycleDetailEvents(
		ctx,
		canonicalAccountKey,
		account,
		cycle.Provider,
		lineageScope,
		cycle.Cycle.ActualStartMS,
		effEndMS,
		scope,
		prices,
		maxQuotaDetailCycleEvents,
	)
	if err != nil {
		return nil, err
	}

	snapInputs := make([]QuotaYieldSnapshotInput, 0, len(snaps))
	for _, snap := range snaps {
		snapInputs = append(snapInputs, QuotaYieldSnapshotInput{
			ID:               snap.ID,
			ObservedAtMS:     snap.ObservedAtMS,
			Source:           snap.Source,
			RemainingPercent: snap.RemainingPercent,
			UsedPercent:      snap.UsedPercent,
			BoundaryAccuracy: snap.BoundaryAccuracy,
			EraIndex:         quotasnapshotrepo.ObservedEraIndexForTimestamp(snap.ObservedAtMS, allowedSnapRanges),
		})
	}

	yieldResult := ComputeQuotaCycleYield(
		cycle.Cycle.ActualStartMS,
		effEndMS,
		cycle.Cycle.State,
		cycle.Cycle.BoundaryAccuracy,
		cycle.Cycle.DurationSeconds,
		snapInputs,
		events,
	)

	detail := &QuotaHistoryCycleDetail{
		CycleID:            cycle.Cycle.ID,
		LogicalWindowID:    cycle.LogicalWindowID,
		ActivationID:       cycle.Cycle.ActivationID,
		SnapshotCount:      len(snaps),
		SnapshotsTruncated: snapsTruncated,
		EventsTruncated:    eventsTruncated,
		QuotaYieldResult:   yieldResult,
	}
	if !scope.Complete {
		detail.Yield.Eligible = false
		detail.Yield.IneligibleReason = "scope_unattributable"
		detail.Yield.TokensPerPP = nil
		detail.Yield.RequestsPerPP = nil
		detail.Yield.CostPerPP = nil
	} else if snapsTruncated || eventsTruncated {
		detail.DegradedReason = "budget_truncated"
		detail.Yield.Eligible = false
		detail.Yield.IneligibleReason = "budget_truncated"
		detail.Yield.TokensPerPP = nil
		detail.Yield.RequestsPerPP = nil
		detail.Yield.CostPerPP = nil
	}
	return detail, nil
}

type boundedKeyInterval struct {
	accountKey string
	fromMS     int64
	toMS       int64
}

func collectCoalescedDetailIntervals(windows []store.AccountWindowUsageQuery) []boundedKeyInterval {
	seen := make(map[boundedKeyInterval]struct{}, len(windows)*2)
	intervals := make([]boundedKeyInterval, 0, len(windows)*2)
	add := func(key string, fromMS, toMS int64) {
		k := strings.TrimSpace(key)
		if k == "" || fromMS >= toMS {
			return
		}
		iv := boundedKeyInterval{accountKey: k, fromMS: fromMS, toMS: toMS}
		if _, ok := seen[iv]; ok {
			return
		}
		seen[iv] = struct{}{}
		intervals = append(intervals, iv)
	}
	for _, w := range windows {
		add(w.AccountKey, w.FromMS, w.ToMS)
		if w.LegacyAccountKeyChecked && strings.TrimSpace(w.LegacyAccountKey) != "" {
			add(w.LegacyAccountKey, w.FromMS, w.ToMS)
		}
	}
	sort.Slice(intervals, func(i, j int) bool {
		if intervals[i].accountKey != intervals[j].accountKey {
			return intervals[i].accountKey < intervals[j].accountKey
		}
		if intervals[i].fromMS != intervals[j].fromMS {
			return intervals[i].fromMS < intervals[j].fromMS
		}
		return intervals[i].toMS < intervals[j].toMS
	})
	return intervals
}

func buildIntervalSQLPredicate(keyExpr, tsExpr string, intervals []boundedKeyInterval) (string, []any) {
	clauses := make([]string, 0, len(intervals))
	args := make([]any, 0, len(intervals)*3)
	for _, iv := range intervals {
		clauses = append(clauses, fmt.Sprintf(`(%s = ? and %s >= ? and %s < ?)`, keyExpr, tsExpr, tsExpr))
		args = append(args, iv.accountKey, iv.fromMS, iv.toMS)
	}
	return "(" + strings.Join(clauses, " or ") + ")", args
}

func readProjectionCoverageStateTx(ctx context.Context, tx *sql.Tx) (coverageEventID int64, latestEventID int64, available bool, projectionComplete bool, err error) {
	var schemaVersion int
	var coverage int64
	err = tx.QueryRowContext(ctx, `select schema_version, coverage_event_id
		from usage_monitoring_rollup_state
		where rollup_name = ?`, usagemonitoring.ProjectionRollupName).Scan(&schemaVersion, &coverage)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || isMissingOptionalTableErr(err, "usage_monitoring_rollup_state") {
			return 0, 0, false, false, nil
		}
		return 0, 0, false, false, err
	}
	if schemaVersion != usagemonitoring.SchemaVersion || coverage <= 0 {
		return 0, 0, false, false, nil
	}
	var latestID int64
	if err := tx.QueryRowContext(ctx, `select coalesce(max(id), 0) from usage_events`).Scan(&latestID); err != nil {
		return 0, 0, false, false, err
	}
	return coverage, latestID, true, coverage >= latestID, nil
}

func isMissingOptionalTableErr(err error, allowedTables ...string) bool {
	if err == nil || len(allowedTables) == 0 {
		return false
	}
	msg := strings.ToLower(err.Error())
	const marker = "no such table:"
	idx := strings.Index(msg, marker)
	if idx < 0 {
		return false
	}
	rest := strings.TrimSpace(msg[idx+len(marker):])
	if rest == "" {
		return false
	}
	end := strings.IndexAny(rest, " \t\r\n,);:")
	if end >= 0 {
		rest = rest[:end]
	}
	rest = strings.Trim(rest, "`\"'[]")
	rest = strings.TrimPrefix(rest, "main.")
	for _, allowed := range allowedTables {
		if rest == strings.ToLower(strings.TrimSpace(allowed)) {
			return true
		}
	}
	return false
}

func (s *Service) loadCycleDetailEvents(
	ctx context.Context,
	canonicalAccountKey string,
	account QuotaHistoryAccountTarget,
	provider string,
	lineageScope credentiallineage.CredentialHistoryScope,
	fromMS, toMS int64,
	scope AccountWindowModelScope,
	prices map[string]store.ModelPrice,
	limit int,
) ([]QuotaYieldEventInput, bool, error) {
	if strings.TrimSpace(canonicalAccountKey) == "" || fromMS >= toMS || !scope.Complete {
		return nil, false, nil
	}
	db := s.store.SQLDB()
	if db == nil {
		return nil, false, nil
	}

	rawQueries := buildCycleAccountWindowQueries(
		0,
		fromMS,
		toMS,
		canonicalAccountKey,
		account,
		provider,
		lineageScope,
	)
	if len(rawQueries) == 0 {
		return nil, false, nil
	}

	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback() }()

	resolvedQueries, err := usageevent.ResolveAccountWindowLegacyKeys(ctx, tx, rawQueries)
	if err != nil {
		return nil, false, err
	}
	ordinaryQueries, historyQueries := usageevent.SplitHistoryAccountWindows(resolvedQueries)
	coalesced := usageevent.CoalesceLineageAccountWindows(ordinaryQueries)
	intervals := collectCoalescedDetailIntervals(coalesced)
	strictHistoryLocators := make(usageevent.CredentialScopeFilter, 0, len(historyQueries))
	for _, hq := range historyQueries {
		if hq.HistoryScope != nil {
			strictHistoryLocators = append(strictHistoryLocators, *hq.HistoryScope)
		}
	}
	if len(intervals) == 0 && len(strictHistoryLocators) == 0 {
		return nil, false, nil
	}

	coverageEventID, latestEventID, projAvailable, projectionComplete, err := readProjectionCoverageStateTx(ctx, tx)
	if err != nil {
		return nil, false, err
	}

	// Bound total raw scan work while letting off-scope rows skip without immediately
	// starving sparse scoped windows; cap matched events at `limit` and raw scanned rows
	// at `rawScanBudget`.
	rawScanBudget := limit * 4
	if rawScanBudget < limit {
		rawScanBudget = limit
	}

	events := make([]QuotaYieldEventInput, 0)
	seenEventID := make(map[int64]struct{})
	truncated := false
	rawScanned := 0

	scanRow := func(
		eventID, tsMS int64,
		requestedModel, analyticsModel, resolvedModel, serviceTier string,
		failedInt int,
		inputTokens, outputTokens, reasoningTokens, rawCachedTokens, rawCacheTokens, cacheReadTokens, cacheCreationTokens, totalTokens int64,
	) bool {
		if _, dup := seenEventID[eventID]; dup {
			return true
		}
		seenEventID[eventID] = struct{}{}
		rawScanned++
		if rawScanned > rawScanBudget {
			truncated = true
			return false
		}
		billingModelValue := firstNonEmptyTrimmed(resolvedModel, analyticsModel)
		statRow := store.AccountWindowModelStat{
			Model:        analyticsModel,
			BillingModel: billingModelValue,
		}
		matched, _ := accountWindowStatMatchesScope(statRow, scope)
		if !matched {
			return true
		}
		if len(events) >= limit {
			truncated = true
			return false
		}
		compatCached := usage.CompatibleCachedTokens(rawCachedTokens, rawCacheTokens, cacheReadTokens, cacheCreationTokens)
		// Match the exact candidate precedence and context-band selection used by list
		// aggregation (usageevent/aggregate.go & usagemonitoring/stats_read.go):
		// billing_model_value -> analytics_model -> requested_model (display/full model).
		pricingModel := billingModelValue
		for _, candidate := range []string{billingModelValue, analyticsModel, requestedModel} {
			c := strings.TrimSpace(candidate)
			if c == "" {
				continue
			}
			if _, ok := prices[c]; ok {
				pricingModel = c
				break
			}
		}
		contextThreshold := int64(model.ModelPriceBaseContextThreshold)
		if price, ok := prices[pricingModel]; ok {
			if tier, okTier := model.SelectModelPriceContextTier(price, inputTokens); okTier {
				contextThreshold = tier.ThresholdTokens
			}
		}
		var longIn, longOut, longCached, longRead, longCreate int64
		if usage.IsLongContextInput(inputTokens) {
			longIn = inputTokens
			longOut = outputTokens
			longCached = compatCached
			longRead = cacheReadTokens
			longCreate = cacheCreationTokens
		}
		cost, priced := pricing.CostForModelCandidatesWithServiceTierComplete(
			[]string{billingModelValue, analyticsModel, requestedModel},
			serviceTier,
			pricing.ModelTokens{
				PricingModel:            pricingModel,
				ContextThresholdTokens:  contextThreshold,
				InputTokens:             inputTokens,
				OutputTokens:            outputTokens,
				ReasoningTokens:         reasoningTokens,
				CachedTokens:            compatCached,
				CacheReadTokens:         cacheReadTokens,
				CacheCreationTokens:     cacheCreationTokens,
				LongInputTokens:         longIn,
				LongOutputTokens:        longOut,
				LongCachedTokens:        longCached,
				LongCacheReadTokens:     longRead,
				LongCacheCreationTokens: longCreate,
			},
			prices,
		)
		events = append(events, QuotaYieldEventInput{
			EventID:     eventID,
			TimestampMS: tsMS,
			TotalTokens: totalTokens,
			Failed:      failedInt != 0,
			Priced:      priced,
			CostUSD:     cost,
		})
		return true
	}

	projModelSQL, projModelArgs := buildScopeModelSQLPreFilter("p.analytics_model", "coalesce(p.resolved_model, '')", scope)
	if projAvailable && len(intervals) > 0 {
		predSQL, predArgs := buildIntervalSQLPredicate("p.account_key", "p.timestamp_ms", intervals)
		args := make([]any, 0, len(predArgs)+len(projModelArgs)+2)
		args = append(args, coverageEventID)
		args = append(args, predArgs...)
		whereModel := ""
		if projModelSQL != "" {
			whereModel = " and " + projModelSQL
			args = append(args, projModelArgs...)
		}
		args = append(args, rawScanBudget+1)
		rows, err := tx.QueryContext(ctx, `select
			p.event_id, p.timestamp_ms, coalesce(p.requested_model, ''), p.analytics_model, coalesce(p.resolved_model, ''),
			coalesce(p.service_tier, ''), p.failed,
			p.normalized_total_input_tokens, p.output_tokens, p.reasoning_tokens,
			p.cached_tokens, p.cache_tokens,
			p.cache_read_tokens, p.cache_creation_tokens, p.total_tokens
		from usage_monitoring_event_projection_v1 p
		where p.event_id <= ? and `+predSQL+whereModel+`
		order by p.timestamp_ms asc, p.event_id asc
		limit ?`, args...)
		if err != nil {
			if isMissingOptionalTableErr(err, "usage_monitoring_event_projection_v1") {
				projAvailable = false
				projectionComplete = false
				coverageEventID = 0
			} else {
				return nil, false, err
			}
		} else {
			for rows.Next() {
				var eventID, tsMS int64
				var requestedModel, analyticsModel, resolvedModel, serviceTier string
				var failedInt int
				var inTok, outTok, reasTok, rawCachedTok, rawCacheTok, readTok, createTok, totalTok int64
				if err := rows.Scan(
					&eventID, &tsMS, &requestedModel, &analyticsModel, &resolvedModel, &serviceTier, &failedInt,
					&inTok, &outTok, &reasTok, &rawCachedTok, &rawCacheTok, &readTok, &createTok, &totalTok,
				); err != nil {
					rows.Close()
					return nil, false, err
				}
				if !scanRow(eventID, tsMS, requestedModel, analyticsModel, resolvedModel, serviceTier, failedInt,
					inTok, outTok, reasTok, rawCachedTok, rawCacheTok, readTok, createTok, totalTok) {
					break
				}
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return nil, false, err
			}
			rows.Close()
		}
	}

	needOrdinaryRaw := len(intervals) > 0 && (!projAvailable || !projectionComplete)
	needStrictHistoryRaw := len(strictHistoryLocators) > 0
	if !truncated && (needOrdinaryRaw || needStrictHistoryRaw) {
		remainingRaw := rawScanBudget - rawScanned
		if remainingRaw <= 0 {
			remainingRaw = 1
		}
		rawIdentity := usageidentity.SQLAccountKeyExpression("e")
		rawRequestedExpr := usageidentity.SQLEffectiveRequestedModelExpression("e.model", "e.requested_model")
		rawModelExpr := usageidentity.SQLRequestAnalyticsModelExpression("e.model", "e.requested_model")
		rawModelSQL, rawModelArgs := buildScopeModelSQLPreFilter(rawModelExpr, "coalesce(e.resolved_model, '')", scope)
		whereModel := ""
		if rawModelSQL != "" {
			whereModel = " and " + rawModelSQL
		}

		var rawQuery string
		var args []any
		if !needStrictHistoryRaw {
			minIntervalFrom, maxIntervalTo := intervalEnvelope(intervals, fromMS, toMS)
			minRawID := int64(0)
			preferPrimaryKeyTail := false
			if projAvailable {
				minRawID = coverageEventID
				if latestEventID >= coverageEventID && latestEventID-coverageEventID <= maxQuotaProjectionTailScanIDSpan {
					preferPrimaryKeyTail = true
				}
			}
			tsExpr := "e.timestamp_ms"
			if preferPrimaryKeyTail {
				// Unary + suppresses idx_usage_events_timestamp so SQLite scans the bounded PK tail (e.id > coverageEventID).
				tsExpr = "+e.timestamp_ms"
			}
			predSQL, predArgs := buildIntervalSQLPredicate(rawIdentity, tsExpr, intervals)
			args = make([]any, 0, len(predArgs)+len(rawModelArgs)+4)
			args = append(args, minRawID, minIntervalFrom, maxIntervalTo)
			args = append(args, predArgs...)
			args = append(args, rawModelArgs...)
			args = append(args, remainingRaw+1)
			rawQuery = `select
				e.id, e.timestamp_ms,
				` + rawRequestedExpr + `,
				` + rawModelExpr + `,
				coalesce(e.resolved_model, ''), coalesce(e.service_tier, ''), coalesce(e.failed, 0),
				coalesce(e.normalized_total_input_tokens, e.input_tokens, 0),
				coalesce(e.output_tokens, 0), coalesce(e.reasoning_tokens, 0),
				coalesce(e.cached_tokens, 0), coalesce(e.cache_tokens, 0),
				coalesce(e.cache_read_tokens, 0), coalesce(e.cache_creation_tokens, 0),
				coalesce(e.total_tokens, 0)
			from usage_events e
			where e.id > ? and ` + tsExpr + ` >= ? and ` + tsExpr + ` < ?
				and ` + predSQL + whereModel + `
			order by ` + tsExpr + ` asc, e.id asc
			limit ?`
		} else {
			// Strict history-only lineage branches must scan raw usage_events across [fromMS, toMS)
			// using exact physical/provider matching and read-time link/revision fences, even when
			// projection already covers ordinary account keys.
			ordinaryPredSQL := "0"
			var ordinaryPredArgs []any
			if len(intervals) > 0 {
				ordinaryPredSQL, ordinaryPredArgs = buildIntervalSQLPredicate(rawIdentity, "e.timestamp_ms", intervals)
			}
			strictConds, strictArgs := strictHistoryLocators.AppendEventConditions("e.", nil, nil)
			strictPredSQL := strings.Join(strictConds, " and ")

			minOrdinaryID := int64(0)
			if projAvailable {
				minOrdinaryID = coverageEventID
			}
			branchClauses := make([]string, 0, 2)
			branchArgs := make([]any, 0, len(ordinaryPredArgs)*2+len(strictArgs)+1)
			if needOrdinaryRaw {
				branchClauses = append(branchClauses, `(e.id > ? and `+ordinaryPredSQL+`)`)
				branchArgs = append(branchArgs, minOrdinaryID)
				branchArgs = append(branchArgs, ordinaryPredArgs...)
			}
			if len(intervals) > 0 {
				branchClauses = append(branchClauses, `((`+strictPredSQL+`) and not `+ordinaryPredSQL+`)`)
				branchArgs = append(branchArgs, strictArgs...)
				branchArgs = append(branchArgs, ordinaryPredArgs...)
			} else {
				branchClauses = append(branchClauses, `(`+strictPredSQL+`)`)
				branchArgs = append(branchArgs, strictArgs...)
			}

			args = make([]any, 0, 2+len(branchArgs)+len(rawModelArgs)+1)
			args = append(args, fromMS, toMS)
			args = append(args, branchArgs...)
			args = append(args, rawModelArgs...)
			args = append(args, remainingRaw+1)
			rawQuery = `select
				e.id, e.timestamp_ms,
				` + rawRequestedExpr + `,
				` + rawModelExpr + `,
				coalesce(e.resolved_model, ''), coalesce(e.service_tier, ''), coalesce(e.failed, 0),
				coalesce(e.normalized_total_input_tokens, e.input_tokens, 0),
				coalesce(e.output_tokens, 0), coalesce(e.reasoning_tokens, 0),
				coalesce(e.cached_tokens, 0), coalesce(e.cache_tokens, 0),
				coalesce(e.cache_read_tokens, 0), coalesce(e.cache_creation_tokens, 0),
				coalesce(e.total_tokens, 0)
			from usage_events e
			where e.timestamp_ms >= ? and e.timestamp_ms < ?
				and (` + strings.Join(branchClauses, " or ") + `)` + whereModel + `
			order by e.timestamp_ms asc, e.id asc
			limit ?`
		}

		rawRows, err := tx.QueryContext(ctx, rawQuery, args...)
		if err != nil {
			return nil, false, err
		}
		defer rawRows.Close()
		for rawRows.Next() {
			var eventID, tsMS int64
			var requestedModel, analyticsModel, resolvedModel, serviceTier string
			var failedInt int
			var inTok, outTok, reasTok, rawCachedTok, rawCacheTok, readTok, createTok, totalTok int64
			if err := rawRows.Scan(
				&eventID, &tsMS, &requestedModel, &analyticsModel, &resolvedModel, &serviceTier, &failedInt,
				&inTok, &outTok, &reasTok, &rawCachedTok, &rawCacheTok, &readTok, &createTok, &totalTok,
			); err != nil {
				return nil, false, err
			}
			if !scanRow(eventID, tsMS, requestedModel, analyticsModel, resolvedModel, serviceTier, failedInt,
				inTok, outTok, reasTok, rawCachedTok, rawCacheTok, readTok, createTok, totalTok) {
				break
			}
		}
		if err := rawRows.Err(); err != nil {
			return nil, false, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, false, err
	}

	if len(events) > 1 {
		sort.Slice(events, func(i, j int) bool {
			if events[i].TimestampMS != events[j].TimestampMS {
				return events[i].TimestampMS < events[j].TimestampMS
			}
			return events[i].EventID < events[j].EventID
		})
	}
	return events, truncated, nil
}

func cycleHasLineageOverlap(lineageScope credentiallineage.CredentialHistoryScope, fromMS, toMS int64) bool {
	if fromMS >= toMS || len(lineageScope.Ancestors) == 0 {
		return false
	}
	for _, anc := range lineageScope.Ancestors {
		if _, _, ok := anc.IntersectsRange(fromMS, toMS); ok {
			return true
		}
	}
	return false
}

func intervalEnvelope(intervals []boundedKeyInterval, fallbackFrom, fallbackTo int64) (int64, int64) {
	if len(intervals) == 0 {
		return fallbackFrom, fallbackTo
	}
	minFrom := intervals[0].fromMS
	maxTo := intervals[0].toMS
	for _, iv := range intervals[1:] {
		if iv.fromMS < minFrom {
			minFrom = iv.fromMS
		}
		if iv.toMS > maxTo {
			maxTo = iv.toMS
		}
	}
	return minFrom, maxTo
}

// buildScopeModelSQLPreFilter returns a strict-superset SQL predicate to filter out
// guaranteed off-scope rows before SQLite LIMIT without ever dropping valid scope matches.
func buildScopeModelSQLPreFilter(analyticsExpr, resolvedExpr string, scope AccountWindowModelScope) (string, []any) {
	if !scope.Complete || scope.Kind == "all" {
		return "", nil
	}
	if codexquota.IsMainScope(scope.Kind, scope.Key) {
		effective := `lower(trim(coalesce(nullif(trim(` + resolvedExpr + `), ''), ` + analyticsExpr + `)))`
		return effective + ` != ?`, []any{codexquota.SparkModelID}
	}
	if len(scope.Models) > 0 {
		clauses := make([]string, 0, len(scope.Models))
		args := make([]any, 0, len(scope.Models)*2)
		for _, m := range scope.Models {
			norm := strings.ToLower(strings.TrimSpace(m))
			if norm == "" {
				continue
			}
			clauses = append(clauses, `(instr(lower(`+analyticsExpr+`), ?) > 0 or instr(lower(`+resolvedExpr+`), ?) > 0)`)
			args = append(args, norm, norm)
		}
		if len(clauses) > 0 {
			return "(" + strings.Join(clauses, " or ") + ")", args
		}
	}
	if scope.Kind == "family" {
		effective := `lower(coalesce(nullif(trim(` + resolvedExpr + `), ''), ` + analyticsExpr + `))`
		switch strings.ToLower(strings.TrimSpace(scope.Key)) {
		case "claude_gpt":
			return `(instr(` + effective + `, 'claude') > 0 or instr(` + effective + `, 'gpt') > 0 or instr(` + effective + `, 'o1') > 0 or instr(` + effective + `, 'o3') > 0 or instr(` + effective + `, 'o4') > 0)`, nil
		case "gemini":
			return `instr(` + effective + `, 'gemini') > 0`, nil
		}
	}
	return "", nil
}

func quotaHistoryTableExists(ctx context.Context, tx *sql.Tx, tableName string) (bool, error) {
	var exists int
	if err := tx.QueryRowContext(ctx, `select exists(
		select 1 from sqlite_master where type = 'table' and name = ?
	)`, tableName).Scan(&exists); err != nil {
		return false, err
	}
	return exists != 0, nil
}

func hasRetainedEvidenceTable(ctx context.Context, tx *sql.Tx) (bool, error) {
	return quotaHistoryTableExists(ctx, tx, usageevent.CodexLegacyIdentityEvidenceTable)
}

func hasDeletedOrPrunedRawUsageEvents(ctx context.Context, tx *sql.Tx) (bool, error) {
	deletedExists, err := quotaHistoryTableExists(ctx, tx, "usage_archive_deleted_coverage_daily")
	if err != nil {
		return false, err
	}
	if deletedExists {
		var hasDeletedRows int
		if err := tx.QueryRowContext(ctx, `select exists(
			select 1 from usage_archive_deleted_coverage_daily limit 1
		)`).Scan(&hasDeletedRows); err != nil {
			return false, err
		}
		if hasDeletedRows != 0 {
			return true, nil
		}
	}
	rollupStateExists, err := quotaHistoryTableExists(ctx, tx, "usage_monitoring_rollup_state")
	if err != nil {
		return false, err
	}
	if rollupStateExists {
		var hasPruned int
		if err := tx.QueryRowContext(ctx, `select exists(
			select 1 from usage_monitoring_rollup_state
			where coverage_event_id > coalesce((select max(id) from usage_events), 0)
			limit 1
		)`).Scan(&hasPruned); err != nil {
			return false, err
		}
		if hasPruned != 0 {
			return true, nil
		}
	}
	return false, nil
}

var (
	_ = sql.ErrNoRows
	_ = math.NaN
)
