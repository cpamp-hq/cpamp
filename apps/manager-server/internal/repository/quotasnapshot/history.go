package quotasnapshot

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
)

const (
	defaultHistoryCyclesLimit = 12
	maxHistoryCyclesLimit     = 30
	maxHistorySnapshotIDs     = 20000
	defaultCycleSnapshotLimit = 10000
)

// HistoryAccountScope restricts quota history reads for one account key to an
// optional inclusive validity interval [ValidFromMS, ValidUntilMS].
// An unbounded scope leaves both bounds nil (used for the current canonical credential).
type HistoryAccountScope struct {
	AccountKey   string
	ValidFromMS  *int64
	ValidUntilMS *int64
}

// ObservedTimeRange restricts snapshot observed_at_ms to an optional inclusive [FromMS, UntilMS].
type ObservedTimeRange struct {
	FromMS  *int64
	UntilMS *int64
}

// HistoryActivationRecord summarizes one activation generation of a logical quota window.
type HistoryActivationRecord struct {
	ID            int64
	WindowID      int64
	Generation    int
	Status        string
	ActivatedAtMS int64
	DeactivatedAt *int64
	CycleCount    int
}

// HistoryWindowRecord summarizes one logical quota window and its activation generations.
type HistoryWindowRecord struct {
	ID                        int64
	AccountKey                string
	Provider                  string
	ProviderWindowID          string
	WindowLabel               string
	WindowKind                string
	WindowMode                string
	ModelScopeKind            string
	ModelScopeKey             string
	ModelIDsJSON              string
	ScopeFingerprint          string
	InventoryScopeKey         string
	RelationshipKind          string
	ContainerProviderWindowID string
	Availability              string
	Generation                int
	FirstSeenAtMS             int64
	LastSeenAtMS              int64
	Activations               []HistoryActivationRecord
}

// HistoryCyclesQuery filters historical quota cycles for one account (and optional bounded lineage scopes).
type HistoryCyclesQuery struct {
	AccountScopes  []HistoryAccountScope
	Provider       string
	WindowID       int64
	ActivationID   int64
	FromMS         *int64
	ToMS           *int64
	NowMS          int64
	PinnedCycleIDs []int64
	Limit          int
}

// HistoryCycleRecord pairs one quota cycle with its owning window metadata and snapshot bounds.
type HistoryCycleRecord struct {
	Cycle                 model.AccountQuotaCycle
	LogicalWindowID       int64
	AccountKey            string
	Provider              string
	ProviderWindowID      string
	WindowLabel           string
	WindowKind            string
	WindowMode            string
	ModelScopeKind        string
	ModelScopeKey         string
	ModelIDsJSON          string
	ActivationGeneration  int
	SnapshotCount         int
	SnapshotCountCapped   bool
	FirstObservedAtMS     *int64
	LastObservedAtMS      *int64
	FirstRemainingPercent *float64
	LastRemainingPercent  *float64
	PlanType              string
	SpansDisjointEras     bool
}

// HistoryCyclesPage returns a page of cycles plus optional older adjacent cycles
// needed to compute previous-cycle comparisons at page boundaries, plus the remaining
// pinned cycle IDs from the page-1 snapshot so pagination membership stays immutable.
type HistoryCyclesPage struct {
	Cycles            []HistoryCycleRecord
	AdjacentByCycleID map[int64]HistoryCycleRecord
	HasMore           bool
	CyclesTruncated   bool
	RemainingCycleIDs []int64
}

type queryExecutor interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func normalizeAccountScopes(scopes []HistoryAccountScope) []HistoryAccountScope {
	out := make([]HistoryAccountScope, 0, len(scopes))
	unbounded := make(map[string]struct{}, len(scopes))
	for _, s := range scopes {
		key := strings.TrimSpace(s.AccountKey)
		if key == "" {
			continue
		}
		if s.ValidFromMS == nil && s.ValidUntilMS == nil {
			unbounded[key] = struct{}{}
		}
	}
	seenUnbounded := make(map[string]struct{}, len(unbounded))
	for _, s := range scopes {
		key := strings.TrimSpace(s.AccountKey)
		if key == "" {
			continue
		}
		if _, ok := unbounded[key]; ok {
			if _, added := seenUnbounded[key]; added {
				continue
			}
			seenUnbounded[key] = struct{}{}
			out = append(out, HistoryAccountScope{AccountKey: key})
			continue
		}
		out = append(out, HistoryAccountScope{
			AccountKey:   key,
			ValidFromMS:  copyInt64Ptr(s.ValidFromMS),
			ValidUntilMS: copyInt64Ptr(s.ValidUntilMS),
		})
	}
	return out
}

func copyInt64Ptr(v *int64) *int64 {
	if v == nil {
		return nil
	}
	c := *v
	return &c
}

func buildCycleAccountScopeSQL(scopes []HistoryAccountScope, windowAlias, cycleAlias string) (string, []any) {
	clauses := make([]string, 0, len(scopes))
	args := make([]any, 0, len(scopes)*4)
	for _, s := range scopes {
		parts := []string{fmt.Sprintf(`%s.account_key = ?`, windowAlias)}
		args = append(args, s.AccountKey)
		if s.ValidUntilMS != nil {
			parts = append(parts, fmt.Sprintf(`%s.actual_start_ms <= ?`, cycleAlias))
			args = append(args, *s.ValidUntilMS)
		}
		if s.ValidFromMS != nil {
			parts = append(parts, fmt.Sprintf(`(coalesce(%s.actual_end_ms, %s.scheduled_end_ms) is null or coalesce(%s.actual_end_ms, %s.scheduled_end_ms) > ? or %s.actual_start_ms >= ?)`,
				cycleAlias, cycleAlias, cycleAlias, cycleAlias, cycleAlias))
			args = append(args, *s.ValidFromMS, *s.ValidFromMS)
		}
		clauses = append(clauses, "("+strings.Join(parts, " and ")+")")
	}
	return "(" + strings.Join(clauses, " or ") + ")", args
}

func buildHistorySnapshotScopeSQL(scopes []HistoryAccountScope, snapshotAlias string) (string, []any) {
	clauses := make([]string, 0, len(scopes))
	args := make([]any, 0, len(scopes)*3)
	for _, s := range scopes {
		parts := []string{fmt.Sprintf(`%s.account_key = ?`, snapshotAlias)}
		args = append(args, s.AccountKey)
		if s.ValidFromMS != nil {
			parts = append(parts, fmt.Sprintf(`%s.observed_at_ms >= ?`, snapshotAlias))
			args = append(args, *s.ValidFromMS)
		}
		if s.ValidUntilMS != nil {
			parts = append(parts, fmt.Sprintf(`%s.observed_at_ms <= ?`, snapshotAlias))
			args = append(args, *s.ValidUntilMS)
		}
		clauses = append(clauses, "("+strings.Join(parts, " and ")+")")
	}
	return "(" + strings.Join(clauses, " or ") + ")", args
}

func buildWindowAccountScopeSQL(scopes []HistoryAccountScope, windowAlias string) (string, []any) {
	clauses := make([]string, 0, len(scopes))
	args := make([]any, 0, len(scopes)*3)
	for _, s := range scopes {
		parts := []string{fmt.Sprintf(`%s.account_key = ?`, windowAlias)}
		args = append(args, s.AccountKey)
		if s.ValidUntilMS != nil {
			parts = append(parts, fmt.Sprintf(`%s.first_seen_at_ms <= ?`, windowAlias))
			args = append(args, *s.ValidUntilMS)
		}
		if s.ValidFromMS != nil {
			parts = append(parts, fmt.Sprintf(`%s.last_seen_at_ms >= ?`, windowAlias))
			args = append(args, *s.ValidFromMS)
		}
		clauses = append(clauses, "("+strings.Join(parts, " and ")+")")
	}
	return "(" + strings.Join(clauses, " or ") + ")", args
}

// ResolveObservedRangesForCycle builds the sorted, normalized, disjoint union of allowed
// observed_at_ms intervals for a cycle, clipping every interval to [cycleStartMS, cycleEndCapMS].
// Returning (nil, true) means no snapshot can be admitted (e.g. empty cycle interval).
func ResolveObservedRangesForCycle(
	scopes []HistoryAccountScope,
	cycleAccountKey string,
	cycleStartMS int64,
	cycleEndCapMS *int64,
	emptyCycle bool,
) ([]ObservedTimeRange, bool) {
	if emptyCycle {
		return nil, true
	}
	var startCapPtr *int64
	if cycleStartMS > 0 {
		v := cycleStartMS
		startCapPtr = &v
	}
	intersectWithBounds := func(fromMS, untilMS *int64) (ObservedTimeRange, bool) {
		effFrom := copyInt64Ptr(fromMS)
		if startCapPtr != nil && (effFrom == nil || *startCapPtr > *effFrom) {
			v := *startCapPtr
			effFrom = &v
		}
		effUntil := copyInt64Ptr(untilMS)
		if cycleEndCapMS != nil && (effUntil == nil || *cycleEndCapMS < *effUntil) {
			v := *cycleEndCapMS
			effUntil = &v
		}
		if effFrom != nil && effUntil != nil && *effFrom > *effUntil {
			return ObservedTimeRange{}, false
		}
		return ObservedTimeRange{FromMS: effFrom, UntilMS: effUntil}, true
	}

	unboundedKey := false
	matched := false
	ranges := make([]ObservedTimeRange, 0, len(scopes))
	for _, s := range scopes {
		if s.AccountKey != cycleAccountKey {
			continue
		}
		matched = true
		if s.ValidFromMS == nil && s.ValidUntilMS == nil {
			unboundedKey = true
			break
		}
		if r, ok := intersectWithBounds(s.ValidFromMS, s.ValidUntilMS); ok {
			ranges = append(ranges, r)
		}
	}
	if !matched {
		return nil, true
	}
	if unboundedKey {
		if startCapPtr == nil && cycleEndCapMS == nil {
			return nil, false
		}
		r, ok := intersectWithBounds(nil, nil)
		if !ok {
			return nil, true
		}
		return []ObservedTimeRange{r}, false
	}
	if len(ranges) == 0 {
		return nil, true
	}
	return mergeObservedTimeRanges(ranges), false
}

func mergeObservedTimeRanges(in []ObservedTimeRange) []ObservedTimeRange {
	if len(in) <= 1 {
		return in
	}
	sorted := append([]ObservedTimeRange(nil), in...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].FromMS == nil && sorted[j].FromMS != nil {
			return true
		}
		if sorted[i].FromMS != nil && sorted[j].FromMS == nil {
			return false
		}
		if sorted[i].FromMS != nil && sorted[j].FromMS != nil && *sorted[i].FromMS != *sorted[j].FromMS {
			return *sorted[i].FromMS < *sorted[j].FromMS
		}
		if sorted[i].UntilMS == nil {
			return false
		}
		if sorted[j].UntilMS == nil {
			return true
		}
		return *sorted[i].UntilMS < *sorted[j].UntilMS
	})
	merged := make([]ObservedTimeRange, 0, len(sorted))
	for _, r := range sorted {
		if len(merged) == 0 {
			merged = append(merged, r)
			continue
		}
		last := &merged[len(merged)-1]
		if last.UntilMS == nil {
			continue
		}
		if r.FromMS == nil || *r.FromMS <= *last.UntilMS+1 {
			if r.UntilMS == nil {
				last.UntilMS = nil
			} else if *r.UntilMS > *last.UntilMS {
				v := *r.UntilMS
				last.UntilMS = &v
			}
			continue
		}
		merged = append(merged, r)
	}
	return merged
}

// ObservedEraIndexForTimestamp returns the 0-based index of the disjoint range
// containing tsMS, or 0 when ranges is unbounded (empty), or -1 if outside all ranges.
func ObservedEraIndexForTimestamp(tsMS int64, ranges []ObservedTimeRange) int {
	if len(ranges) == 0 {
		return 0
	}
	for i, r := range ranges {
		if r.FromMS != nil && tsMS < *r.FromMS {
			continue
		}
		if r.UntilMS != nil && tsMS > *r.UntilMS {
			continue
		}
		return i
	}
	return -1
}
func buildObservedRangesSQL(colExpr string, ranges []ObservedTimeRange) (string, []any) {
	if len(ranges) == 0 {
		return "", nil
	}
	clauses := make([]string, 0, len(ranges))
	args := make([]any, 0, len(ranges)*2)
	for _, r := range ranges {
		parts := make([]string, 0, 2)
		if r.FromMS != nil {
			parts = append(parts, fmt.Sprintf(`%s >= ?`, colExpr))
			args = append(args, *r.FromMS)
		}
		if r.UntilMS != nil {
			parts = append(parts, fmt.Sprintf(`%s <= ?`, colExpr))
			args = append(args, *r.UntilMS)
		}
		if len(parts) == 0 {
			return "", nil
		}
		clauses = append(clauses, "("+strings.Join(parts, " and ")+")")
	}
	return "(" + strings.Join(clauses, " or ") + ")", args
}

func cycleEffectiveEndCapMS(cycle model.AccountQuotaCycle, nowMS int64) (capMS *int64, empty bool) {
	if cycle.ActualEndMS != nil {
		if *cycle.ActualEndMS <= cycle.ActualStartMS {
			return nil, true
		}
		v := *cycle.ActualEndMS
		return &v, false
	}
	if cycle.ScheduledEndMS != nil && *cycle.ScheduledEndMS >= cycle.ActualStartMS {
		end := *cycle.ScheduledEndMS
		if nowMS > 0 && nowMS < end {
			end = nowMS
		}
		if end <= cycle.ActualStartMS {
			return nil, true
		}
		return &end, false
	}
	if nowMS > 0 {
		if nowMS <= cycle.ActualStartMS {
			return nil, true
		}
		v := nowMS
		return &v, false
	}
	return nil, false
}

func sqlPlaceholders(count int) string {
	if count <= 0 {
		return ""
	}
	return strings.TrimRight(strings.Repeat("?,", count), ",")
}

func (r *repository) ListHistoryWindows(
	ctx context.Context,
	accountScopes []HistoryAccountScope,
	provider string,
) ([]HistoryWindowRecord, error) {
	scopes := normalizeAccountScopes(accountScopes)
	if len(scopes) == 0 {
		return []HistoryWindowRecord{}, nil
	}
	unboundedKeys := make(map[string]struct{}, len(scopes))
	for _, s := range scopes {
		if s.ValidFromMS == nil && s.ValidUntilMS == nil {
			unboundedKeys[s.AccountKey] = struct{}{}
		}
	}

	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	snapScopeSQL, snapScopeArgs := buildHistorySnapshotScopeSQL(scopes, "s")
	appliedSnapshotObsSQL := `exists (
		select 1 from account_quota_observations o
		where o.id = s.observation_id and o.lifecycle_applied = 1
	)`
	scopeSQL, scopeArgs := buildWindowAccountScopeSQL(scopes, "w")
	where := []string{
		scopeSQL,
		excludeLegacyCodexWorkspaceSnapshotSQL("w"),
	}
	args := make([]any, 0, len(snapScopeArgs)+len(scopeArgs)+1)
	args = append(args, snapScopeArgs...)
	args = append(args, scopeArgs...)
	if trimmedProvider := strings.TrimSpace(provider); trimmedProvider != "" {
		where = append(where, `w.provider = ?`)
		args = append(args, trimmedProvider)
	}

	rows, err := tx.QueryContext(ctx, `select
		w.id, w.account_key, w.provider, w.provider_window_id,
		coalesce((
			select s.window_label from account_quota_snapshots s
			where s.logical_window_id = w.id
				and s.account_key = w.account_key
				and s.provider = w.provider
				and `+snapScopeSQL+`
				and `+excludeLegacyCodexWorkspaceSnapshotSQL("s")+`
				and `+appliedSnapshotObsSQL+`
				and coalesce(trim(s.window_label), '') <> ''
			order by s.observed_at_ms desc, s.id desc
			limit 1
		), '') as window_label,
		w.window_kind, w.window_mode, w.model_scope_kind,
		coalesce(w.model_scope_key, ''), coalesce(w.model_ids_json, ''),
		coalesce(w.scope_fingerprint, ''), coalesce(w.inventory_scope_key, ''),
		coalesce(w.relationship_kind, ''), coalesce(w.container_provider_window_id, ''),
		w.availability, w.generation, w.first_seen_at_ms, w.last_seen_at_ms
	from account_quota_windows w
	where `+strings.Join(where, " and ")+`
	order by
		case w.availability when 'active' then 0 when 'missing' then 1 else 2 end,
		w.last_seen_at_ms desc, w.id desc`, args...)
	if err != nil {
		return nil, err
	}

	windows := make([]HistoryWindowRecord, 0)
	windowIndex := make(map[int64]int)
	windowIDs := make([]any, 0)
	for rows.Next() {
		var rec HistoryWindowRecord
		if err := rows.Scan(
			&rec.ID,
			&rec.AccountKey,
			&rec.Provider,
			&rec.ProviderWindowID,
			&rec.WindowLabel,
			&rec.WindowKind,
			&rec.WindowMode,
			&rec.ModelScopeKind,
			&rec.ModelScopeKey,
			&rec.ModelIDsJSON,
			&rec.ScopeFingerprint,
			&rec.InventoryScopeKey,
			&rec.RelationshipKind,
			&rec.ContainerProviderWindowID,
			&rec.Availability,
			&rec.Generation,
			&rec.FirstSeenAtMS,
			&rec.LastSeenAtMS,
		); err != nil {
			rows.Close()
			return nil, err
		}
		windowIndex[rec.ID] = len(windows)
		windows = append(windows, rec)
		windowIDs = append(windowIDs, rec.ID)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if len(windows) == 0 {
		return windows, nil
	}

	cycleScopeSQL, cycleScopeArgs := buildCycleAccountScopeSQL(scopes, "w", "c")
	actArgs := make([]any, 0, len(cycleScopeArgs)+len(snapScopeArgs)*2+len(windowIDs))
	actArgs = append(actArgs, cycleScopeArgs...)
	actArgs = append(actArgs, snapScopeArgs...)
	actArgs = append(actArgs, windowIDs...)
	actArgs = append(actArgs, snapScopeArgs...)
	actRows, err := tx.QueryContext(ctx, `select
		a.id, a.window_id, a.generation, a.status, a.activated_at_ms, a.deactivated_at_ms,
		(
			select count(*)
			from account_quota_cycles c
			where c.activation_id = a.id and `+cycleScopeSQL+`
				and exists (
					select 1 from account_quota_snapshots s
					where s.cycle_id = c.id
						and s.activation_id = a.id
						and s.logical_window_id = w.id
						and s.account_key = w.account_key
						and s.provider = w.provider
						and `+snapScopeSQL+`
						and `+excludeLegacyCodexWorkspaceSnapshotSQL("s")+`
						and `+appliedSnapshotObsSQL+`
				)
		) as cycle_count
	from account_quota_window_activations a
	join account_quota_windows w on w.id = a.window_id
	where a.window_id in (`+sqlPlaceholders(len(windowIDs))+`)
		and exists (
			select 1 from account_quota_snapshots s
			where s.activation_id = a.id
				and s.logical_window_id = w.id
				and s.account_key = w.account_key
				and s.provider = w.provider
				and `+snapScopeSQL+`
				and `+excludeLegacyCodexWorkspaceSnapshotSQL("s")+`
				and `+appliedSnapshotObsSQL+`
		)
	order by a.window_id asc, a.generation desc, a.id desc`, actArgs...)
	if err != nil {
		return nil, err
	}
	defer actRows.Close()

	for actRows.Next() {
		var act HistoryActivationRecord
		var deactivatedAt sql.NullInt64
		if err := actRows.Scan(
			&act.ID,
			&act.WindowID,
			&act.Generation,
			&act.Status,
			&act.ActivatedAtMS,
			&deactivatedAt,
			&act.CycleCount,
		); err != nil {
			return nil, err
		}
		act.DeactivatedAt = int64Pointer(deactivatedAt)
		if idx, ok := windowIndex[act.WindowID]; ok {
			windows[idx].Activations = append(windows[idx].Activations, act)
		}
	}
	if err := actRows.Err(); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}

	filtered := make([]HistoryWindowRecord, 0, len(windows))
	for _, win := range windows {
		if len(win.Activations) == 0 {
			if _, isCanonical := unboundedKeys[win.AccountKey]; !isCanonical {
				continue
			}
		}
		filtered = append(filtered, win)
	}
	return filtered, nil
}

func (r *repository) ListHistoryCycles(
	ctx context.Context,
	query HistoryCyclesQuery,
) (HistoryCyclesPage, error) {
	scopes := normalizeAccountScopes(query.AccountScopes)
	if len(scopes) == 0 {
		return HistoryCyclesPage{AdjacentByCycleID: map[int64]HistoryCycleRecord{}}, nil
	}
	limit := query.Limit
	if limit <= 0 {
		limit = defaultHistoryCyclesLimit
	}
	if limit > maxHistoryCyclesLimit {
		limit = maxHistoryCyclesLimit
	}

	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return HistoryCyclesPage{}, err
	}
	defer func() { _ = tx.Rollback() }()

	scopeSQL, scopeArgs := buildCycleAccountScopeSQL(scopes, "w", "c")
	var pageIDs []int64
	var remainingIDs []int64
	cyclesTruncated := false

	if len(query.PinnedCycleIDs) > 0 {
		// Page 2+: strictly honor the immutable membership snapshotted on page 1.
		if len(query.PinnedCycleIDs) > limit {
			pageIDs = append([]int64(nil), query.PinnedCycleIDs[:limit]...)
			remainingIDs = append([]int64(nil), query.PinnedCycleIDs[limit:]...)
		} else {
			pageIDs = append([]int64(nil), query.PinnedCycleIDs...)
		}
	} else {
		// Page 1: snapshot the full ordered matching cycle IDs atomically inside this
		// read-only transaction (up to maxHistorySnapshotIDs) so live lifecycle mutations
		// to actual_start_ms / actual_end_ms can never shift, skip, or duplicate cycles
		// across subsequent pages.
		where := []string{
			scopeSQL,
			excludeLegacyCodexWorkspaceSnapshotSQL("w"),
		}
		args := make([]any, 0, len(scopeArgs)+8)
		args = append(args, scopeArgs...)
		if trimmedProvider := strings.TrimSpace(query.Provider); trimmedProvider != "" {
			where = append(where, `w.provider = ?`)
			args = append(args, trimmedProvider)
		}
		if query.WindowID > 0 {
			where = append(where, `w.id = ?`)
			args = append(args, query.WindowID)
		}
		if query.ActivationID > 0 {
			where = append(where, `a.id = ?`)
			args = append(args, query.ActivationID)
		}
		if query.ToMS != nil {
			where = append(where, `c.actual_start_ms < ?`)
			args = append(args, *query.ToMS)
		}
		if query.FromMS != nil {
			where = append(where, `(coalesce(c.actual_end_ms, c.scheduled_end_ms) is null or coalesce(c.actual_end_ms, c.scheduled_end_ms) > ? or c.actual_start_ms >= ?)`)
			args = append(args, *query.FromMS, *query.FromMS)
		}
		args = append(args, maxHistorySnapshotIDs+1)

		idRows, err := tx.QueryContext(ctx, `select c.id
			from account_quota_cycles c
			join account_quota_window_activations a on a.id = c.activation_id
			join account_quota_windows w on w.id = a.window_id
			where `+strings.Join(where, " and ")+`
			order by c.actual_start_ms desc, c.id desc
			limit ?`, args...)
		if err != nil {
			return HistoryCyclesPage{}, err
		}
		allIDs := make([]int64, 0, limit)
		for idRows.Next() {
			var id int64
			if scanErr := idRows.Scan(&id); scanErr != nil {
				idRows.Close()
				return HistoryCyclesPage{}, scanErr
			}
			allIDs = append(allIDs, id)
		}
		if err := idRows.Err(); err != nil {
			idRows.Close()
			return HistoryCyclesPage{}, err
		}
		idRows.Close()

		if len(allIDs) > maxHistorySnapshotIDs {
			cyclesTruncated = true
			allIDs = allIDs[:maxHistorySnapshotIDs]
		}

		if len(allIDs) > limit {
			pageIDs = allIDs[:limit]
			remainingIDs = allIDs[limit:]
		} else {
			pageIDs = allIDs
		}
	}

	page := HistoryCyclesPage{
		AdjacentByCycleID: make(map[int64]HistoryCycleRecord),
		HasMore:           len(remainingIDs) > 0,
		CyclesTruncated:   cyclesTruncated,
		RemainingCycleIDs: remainingIDs,
	}
	if len(pageIDs) == 0 {
		return page, tx.Commit()
	}

	where := []string{
		`c.id in (` + sqlPlaceholders(len(pageIDs)) + `)`,
		scopeSQL,
		excludeLegacyCodexWorkspaceSnapshotSQL("w"),
	}
	args := make([]any, 0, len(pageIDs)+len(scopeArgs)+3)
	for _, id := range pageIDs {
		args = append(args, id)
	}
	args = append(args, scopeArgs...)
	if trimmedProvider := strings.TrimSpace(query.Provider); trimmedProvider != "" {
		where = append(where, `w.provider = ?`)
		args = append(args, trimmedProvider)
	}
	if query.WindowID > 0 {
		where = append(where, `w.id = ?`)
		args = append(args, query.WindowID)
	}
	if query.ActivationID > 0 {
		where = append(where, `a.id = ?`)
		args = append(args, query.ActivationID)
	}

	fetched, err := r.queryHistoryCyclesExec(ctx, tx, where, args, ``)
	if err != nil {
		return HistoryCyclesPage{}, err
	}
	byID := make(map[int64]HistoryCycleRecord, len(fetched))
	for _, rec := range fetched {
		byID[rec.Cycle.ID] = rec
	}
	cycles := make([]HistoryCycleRecord, 0, len(pageIDs))
	for _, id := range pageIDs {
		if rec, ok := byID[id]; ok {
			cycles = append(cycles, rec)
		}
	}
	page.Cycles = cycles
	if len(cycles) == 0 {
		return page, tx.Commit()
	}

	cycleIDsToEnrich := make([]HistoryCycleRecord, 0, len(cycles)*2)
	seenEnrich := make(map[int64]struct{}, len(cycles)*2)
	for _, rec := range cycles {
		seenEnrich[rec.Cycle.ID] = struct{}{}
		cycleIDsToEnrich = append(cycleIDsToEnrich, rec)
	}

	for _, rec := range cycles {
		adjWhere := []string{
			`a.id = ?`,
			scopeSQL,
			excludeLegacyCodexWorkspaceSnapshotSQL("w"),
			`(c.actual_start_ms < ? or (c.actual_start_ms = ? and c.id < ?))`,
		}
		adjArgs := make([]any, 0, len(scopeArgs)+5)
		adjArgs = append(adjArgs, rec.Cycle.ActivationID)
		adjArgs = append(adjArgs, scopeArgs...)
		adjArgs = append(adjArgs, rec.Cycle.ActualStartMS, rec.Cycle.ActualStartMS, rec.Cycle.ID, 1)
		olderRows, err := r.queryHistoryCyclesExec(ctx, tx, adjWhere, adjArgs, `order by c.actual_start_ms desc, c.id desc limit ?`)
		if err != nil {
			return HistoryCyclesPage{}, err
		}
		if len(olderRows) > 0 {
			page.AdjacentByCycleID[rec.Cycle.ID] = olderRows[0]
			if _, ok := seenEnrich[olderRows[0].Cycle.ID]; !ok {
				seenEnrich[olderRows[0].Cycle.ID] = struct{}{}
				cycleIDsToEnrich = append(cycleIDsToEnrich, olderRows[0])
			}
		}
	}

	summaries, err := r.loadCycleSnapshotSummariesExec(ctx, tx, cycleIDsToEnrich, scopes, query.NowMS)
	if err != nil {
		return HistoryCyclesPage{}, err
	}
	for i := range page.Cycles {
		applyCycleSnapshotSummary(&page.Cycles[i], summaries[page.Cycles[i].Cycle.ID])
	}
	for cycleID, adj := range page.AdjacentByCycleID {
		applyCycleSnapshotSummary(&adj, summaries[adj.Cycle.ID])
		page.AdjacentByCycleID[cycleID] = adj
	}
	if err := tx.Commit(); err != nil {
		return HistoryCyclesPage{}, err
	}
	return page, nil
}

func (r *repository) GetHistoryCycleByID(
	ctx context.Context,
	cycleID int64,
	accountScopes []HistoryAccountScope,
	provider string,
	windowID, activationID int64,
	nowMS int64,
) (*HistoryCycleRecord, error) {
	scopes := normalizeAccountScopes(accountScopes)
	if cycleID <= 0 || len(scopes) == 0 {
		return nil, nil
	}
	scopeSQL, scopeArgs := buildCycleAccountScopeSQL(scopes, "w", "c")
	where := []string{
		`c.id = ?`,
		scopeSQL,
		excludeLegacyCodexWorkspaceSnapshotSQL("w"),
	}
	args := make([]any, 0, len(scopeArgs)+5)
	args = append(args, cycleID)
	args = append(args, scopeArgs...)
	if trimmedProvider := strings.TrimSpace(provider); trimmedProvider != "" {
		where = append(where, `w.provider = ?`)
		args = append(args, trimmedProvider)
	}
	if windowID > 0 {
		where = append(where, `w.id = ?`)
		args = append(args, windowID)
	}
	if activationID > 0 {
		where = append(where, `a.id = ?`)
		args = append(args, activationID)
	}
	args = append(args, 1)

	cycles, err := r.queryHistoryCyclesExec(ctx, r.db, where, args, `limit ?`)
	if err != nil {
		return nil, err
	}
	if len(cycles) == 0 {
		return nil, nil
	}
	summaries, err := r.loadCycleSnapshotSummariesExec(ctx, r.db, cycles[:1], scopes, nowMS)
	if err != nil {
		return nil, err
	}
	applyCycleSnapshotSummary(&cycles[0], summaries[cycles[0].Cycle.ID])
	rec := cycles[0]
	return &rec, nil
}

func (r *repository) ListCycleSnapshots(
	ctx context.Context,
	cycleID int64,
	allowedRanges []ObservedTimeRange,
	limit int,
) ([]model.AccountQuotaSnapshot, bool, error) {
	if cycleID <= 0 {
		return []model.AccountQuotaSnapshot{}, false, nil
	}
	if limit <= 0 {
		limit = defaultCycleSnapshotLimit
	}
	where := []string{
		`s.cycle_id = ?`,
		excludeLegacyCodexWorkspaceSnapshotSQL("s"),
		`(s.observation_id is null or exists (
			select 1 from account_quota_observations o
			where o.id = s.observation_id and o.lifecycle_applied = 1
		))`,
	}
	args := make([]any, 0, 2+len(allowedRanges)*2)
	args = append(args, cycleID)
	if rangeSQL, rangeArgs := buildObservedRangesSQL("s.observed_at_ms", allowedRanges); rangeSQL != "" {
		where = append(where, rangeSQL)
		args = append(args, rangeArgs...)
	}
	args = append(args, limit+1)

	rows, err := r.db.QueryContext(ctx, `select
		s.id, coalesce(s.observation_id, 0), coalesce(s.logical_window_id, 0),
		coalesce(s.activation_id, 0), coalesce(s.cycle_id, 0),
		s.account_key, s.provider, s.provider_window_id, s.window_kind, s.window_mode,
		s.model_scope_kind, coalesce(s.model_scope_key, ''), coalesce(s.model_ids_json, ''),
		coalesce(s.scope_fingerprint, ''), coalesce(s.content_hash, ''),
		s.source, coalesce(s.source_observation_id, ''), s.observed_at_ms,
		s.boundary_accuracy, s.cycle_start_ms, s.cycle_end_ms, s.duration_seconds,
		s.used_percent, s.remaining_percent, s.used_value, s.limit_value,
		coalesce(s.quota_unit, ''), s.reset_credits_available,
		coalesce(s.reset_credits_json, ''), coalesce(s.plan_type, ''),
		coalesce(s.window_label, ''), s.created_at_ms
	from account_quota_snapshots s
	where `+strings.Join(where, " and ")+`
	order by s.observed_at_ms asc, s.id asc
	limit ?`, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()

	items := make([]model.AccountQuotaSnapshot, 0)
	for rows.Next() {
		var item model.AccountQuotaSnapshot
		var cycleStartMS, cycleEndMS, durationSeconds, resetCreditsAvailable sql.NullInt64
		var usedPercent, remainingPercent, usedValue, limitValue sql.NullFloat64
		if err := rows.Scan(
			&item.ID,
			&item.ObservationID,
			&item.LogicalWindowID,
			&item.ActivationID,
			&item.CycleID,
			&item.AccountKey,
			&item.Provider,
			&item.ProviderWindowID,
			&item.WindowKind,
			&item.WindowMode,
			&item.ModelScopeKind,
			&item.ModelScopeKey,
			&item.ModelIDsJSON,
			&item.ScopeFingerprint,
			&item.ContentHash,
			&item.Source,
			&item.SourceObservationID,
			&item.ObservedAtMS,
			&item.BoundaryAccuracy,
			&cycleStartMS,
			&cycleEndMS,
			&durationSeconds,
			&usedPercent,
			&remainingPercent,
			&usedValue,
			&limitValue,
			&item.QuotaUnit,
			&resetCreditsAvailable,
			&item.ResetCreditsJSON,
			&item.PlanType,
			&item.WindowLabel,
			&item.CreatedAtMS,
		); err != nil {
			return nil, false, err
		}
		item.CycleStartMS = int64Pointer(cycleStartMS)
		item.CycleEndMS = int64Pointer(cycleEndMS)
		item.DurationSeconds = int64Pointer(durationSeconds)
		item.UsedPercent = float64Pointer(usedPercent)
		item.RemainingPercent = float64Pointer(remainingPercent)
		item.UsedValue = float64Pointer(usedValue)
		item.LimitValue = float64Pointer(limitValue)
		item.ResetCreditsAvailable = int64Pointer(resetCreditsAvailable)
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	truncated := false
	if len(items) > limit {
		truncated = true
		items = items[:limit]
	}
	return items, truncated, nil
}

func (r *repository) queryHistoryCyclesExec(
	ctx context.Context,
	exec queryExecutor,
	where []string,
	args []any,
	suffix string,
) ([]HistoryCycleRecord, error) {
	rows, err := exec.QueryContext(ctx, `select
		c.id, c.activation_id, c.provider_cycle_key, c.state,
		c.scheduled_start_ms, c.scheduled_end_ms, c.actual_start_ms, c.actual_end_ms,
		c.duration_seconds, c.boundary_accuracy, coalesce(c.end_reason, ''),
		c.first_observation_id, c.last_observation_id, c.parent_cycle_id,
		c.created_at_ms, c.updated_at_ms,
		w.id, w.account_key, w.provider, w.provider_window_id,
		w.window_kind, w.window_mode, w.model_scope_kind,
		coalesce(w.model_scope_key, ''), coalesce(w.model_ids_json, ''),
		a.generation
	from account_quota_cycles c
	join account_quota_window_activations a on a.id = c.activation_id
	join account_quota_windows w on w.id = a.window_id
	where `+strings.Join(where, " and ")+`
	`+suffix, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]HistoryCycleRecord, 0)
	for rows.Next() {
		var rec HistoryCycleRecord
		var schedStart, schedEnd, actualEnd, dur, firstObs, lastObs, parentID sql.NullInt64
		if err := rows.Scan(
			&rec.Cycle.ID,
			&rec.Cycle.ActivationID,
			&rec.Cycle.ProviderCycleKey,
			&rec.Cycle.State,
			&schedStart,
			&schedEnd,
			&rec.Cycle.ActualStartMS,
			&actualEnd,
			&dur,
			&rec.Cycle.BoundaryAccuracy,
			&rec.Cycle.EndReason,
			&firstObs,
			&lastObs,
			&parentID,
			&rec.Cycle.CreatedAtMS,
			&rec.Cycle.UpdatedAtMS,
			&rec.LogicalWindowID,
			&rec.AccountKey,
			&rec.Provider,
			&rec.ProviderWindowID,
			&rec.WindowKind,
			&rec.WindowMode,
			&rec.ModelScopeKind,
			&rec.ModelScopeKey,
			&rec.ModelIDsJSON,
			&rec.ActivationGeneration,
		); err != nil {
			return nil, err
		}
		rec.Cycle.ScheduledStartMS = int64Pointer(schedStart)
		rec.Cycle.ScheduledEndMS = int64Pointer(schedEnd)
		rec.Cycle.ActualEndMS = int64Pointer(actualEnd)
		rec.Cycle.DurationSeconds = int64Pointer(dur)
		rec.Cycle.FirstObservationID = int64Pointer(firstObs)
		rec.Cycle.LastObservationID = int64Pointer(lastObs)
		rec.Cycle.ParentCycleID = int64Pointer(parentID)
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

type cycleSnapshotSummary struct {
	count                 int
	firstObservedAtMS     *int64
	lastObservedAtMS      *int64
	firstRemainingPercent *float64
	lastRemainingPercent  *float64
	planType              string
	windowLabel           string
	spansDisjointEras     bool
}

func (r *repository) loadCycleSnapshotSummariesExec(
	ctx context.Context,
	exec queryExecutor,
	cycles []HistoryCycleRecord,
	scopes []HistoryAccountScope,
	nowMS int64,
) (map[int64]cycleSnapshotSummary, error) {
	result := make(map[int64]cycleSnapshotSummary, len(cycles))
	if len(cycles) == 0 {
		return result, nil
	}
	validFilter := excludeLegacyCodexWorkspaceSnapshotSQL("s") + ` and (s.observation_id is null or exists (
		select 1 from account_quota_observations o
		where o.id = s.observation_id and o.lifecycle_applied = 1
	))`

	for _, rec := range cycles {
		endCapMS, emptyCycle := cycleEffectiveEndCapMS(rec.Cycle, nowMS)
		allowedRanges, denyAll := ResolveObservedRangesForCycle(scopes, rec.AccountKey, rec.Cycle.ActualStartMS, endCapMS, emptyCycle)
		if denyAll {
			result[rec.Cycle.ID] = cycleSnapshotSummary{}
			continue
		}

		whereParts := []string{`s.cycle_id = ?`, validFilter}
		baseArgs := make([]any, 0, 1+len(allowedRanges)*2)
		baseArgs = append(baseArgs, rec.Cycle.ID)
		if rangeSQL, rangeArgs := buildObservedRangesSQL("s.observed_at_ms", allowedRanges); rangeSQL != "" {
			whereParts = append(whereParts, rangeSQL)
			baseArgs = append(baseArgs, rangeArgs...)
		}
		whereSQL := strings.Join(whereParts, " and ")

		var summary cycleSnapshotSummary
		countArgs := append(append([]any{}, baseArgs...), defaultCycleSnapshotLimit+1)
		if err := exec.QueryRowContext(ctx, `select count(*) from (
			select 1 from account_quota_snapshots s where `+whereSQL+` limit ?
		)`, countArgs...).Scan(&summary.count); err != nil {
			return nil, err
		}
		if summary.count == 0 {
			result[rec.Cycle.ID] = summary
			continue
		}

		var firstObs sql.NullInt64
		var firstRem sql.NullFloat64
		if err := exec.QueryRowContext(ctx, `select
			s.observed_at_ms,
			coalesce(s.remaining_percent, case when s.used_percent is not null then 100.0 - s.used_percent end)
		from account_quota_snapshots s
		where `+whereSQL+`
		order by s.observed_at_ms asc, s.id asc
		limit 1`, baseArgs...).Scan(&firstObs, &firstRem); err != nil && err != sql.ErrNoRows {
			return nil, err
		}
		summary.firstObservedAtMS = int64Pointer(firstObs)
		summary.firstRemainingPercent = float64Pointer(firstRem)

		var lastObs sql.NullInt64
		var lastRem sql.NullFloat64
		var planType sql.NullString
		if err := exec.QueryRowContext(ctx, `select
			s.observed_at_ms,
			coalesce(s.remaining_percent, case when s.used_percent is not null then 100.0 - s.used_percent end),
			coalesce(s.plan_type, '')
		from account_quota_snapshots s
		where `+whereSQL+`
		order by s.observed_at_ms desc, s.id desc
		limit 1`, baseArgs...).Scan(&lastObs, &lastRem, &planType); err != nil && err != sql.ErrNoRows {
			return nil, err
		}
		summary.lastObservedAtMS = int64Pointer(lastObs)
		summary.lastRemainingPercent = float64Pointer(lastRem)
		summary.planType = strings.TrimSpace(planType.String)

		labelWhereParts := []string{
			`s.cycle_id = ?`,
			excludeLegacyCodexWorkspaceSnapshotSQL("s"),
			`exists (select 1 from account_quota_observations o where o.id = s.observation_id and o.lifecycle_applied = 1)`,
			`coalesce(trim(s.window_label), '') <> ''`,
		}
		labelArgs := make([]any, 0, 1+len(allowedRanges)*2)
		labelArgs = append(labelArgs, rec.Cycle.ID)
		if rangeSQL, rangeArgs := buildObservedRangesSQL("s.observed_at_ms", allowedRanges); rangeSQL != "" {
			labelWhereParts = append(labelWhereParts, rangeSQL)
			labelArgs = append(labelArgs, rangeArgs...)
		}
		var cycleLabel sql.NullString
		if err := exec.QueryRowContext(ctx, `select s.window_label
		from account_quota_snapshots s
		where `+strings.Join(labelWhereParts, " and ")+`
		order by s.observed_at_ms desc, s.id desc
		limit 1`, labelArgs...).Scan(&cycleLabel); err != nil && err != sql.ErrNoRows {
			return nil, err
		}
		summary.windowLabel = strings.TrimSpace(cycleLabel.String)

		if len(allowedRanges) > 1 && summary.firstObservedAtMS != nil && summary.lastObservedAtMS != nil {
			firstEra := ObservedEraIndexForTimestamp(*summary.firstObservedAtMS, allowedRanges)
			lastEra := ObservedEraIndexForTimestamp(*summary.lastObservedAtMS, allowedRanges)
			if firstEra != lastEra {
				summary.spansDisjointEras = true
			}
		}
		result[rec.Cycle.ID] = summary
	}
	return result, nil
}

func applyCycleSnapshotSummary(rec *HistoryCycleRecord, summary cycleSnapshotSummary) {
	if summary.count > defaultCycleSnapshotLimit {
		rec.SnapshotCount = defaultCycleSnapshotLimit
		rec.SnapshotCountCapped = true
	} else {
		rec.SnapshotCount = summary.count
		rec.SnapshotCountCapped = false
	}
	rec.WindowLabel = summary.windowLabel
	rec.FirstObservedAtMS = summary.firstObservedAtMS
	rec.LastObservedAtMS = summary.lastObservedAtMS
	rec.FirstRemainingPercent = summary.firstRemainingPercent
	rec.LastRemainingPercent = summary.lastRemainingPercent
	rec.PlanType = summary.planType
	rec.SpansDisjointEras = summary.spansDisjointEras
}
