package usageevent

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usage"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usageidentity"
)
const (
	maxSessionIDBytes                = 512
	maxSessionDisplayFieldBytes      = 192
	maxSessionIdentityFieldBytes     = 64 * 1024
	maxSessionOversizedIdentityBytes = 4 * 1024 * 1024
	maxSessionUserAgentChars         = 512
	maxSessionWindowRows             = 100_000
	maxSessionAncestorRows           = 1_000_000
	maxSessionAncestorIdentities     = maxSessionWindowRows
	sessionAncestorBatchSize     = 128
	maxUnindexedSessionRows      = 20_000
	sessionAncestorIndex           = "idx_usage_events_session_ancestry"
	sessionParentIndex             = "idx_usage_events_session_parent"

	// Match strings.TrimSpace's Unicode White_Space set. SQLite lower only
	// needs to handle ASCII: a valid Key digest has 64 ASCII hex digits.
	// Keep these expressions in sync with the registered partial index.
	sessionKeySQL                  = `lower(trim(api_key_hash, char(9,10,11,12,13,32,133,160,5760,8192,8193,8194,8195,8196,8197,8198,8199,8200,8201,8202,8232,8233,8239,8287,12288)))`
	sessionIDSQL                   = `cast(session_id as text) collate binary`
	sessionParentIDSQL             = `cast(parent_session_id as text) collate binary`
	sessionIndexPredicateSQL       = `length(cast(api_key_hash as blob)) <= 128
		and length(cast(session_id as blob)) between 1 and 512`
	sessionParentIndexPredicateSQL = `length(cast(api_key_hash as blob)) <= 128
		and length(cast(session_id as blob)) between 1 and 512
		and length(cast(parent_session_id as blob)) between 1 and 512`
)

var (
	ErrSessionScanBudget = errors.New("session event scan exceeds work limits")
	// ErrSessionAncestorIndexUnavailable is not resolved by narrowing the activity window.
	ErrSessionAncestorIndexUnavailable = errors.New("session ancestor lookup requires database index preparation")
)

// SessionIdentity is meaningful only inside the enclosing manager's event database.
// The digest is from the client Key column, never from the upstream credential.
// These values are transient and must never be serialized to the client.
type SessionIdentity struct {
	KeyDigest string
	SessionID string
}

// SessionEdge is independent of analytics activity filters. An invalid parent
// cannot be treated as a root declaration.
type SessionEdge struct {
	Identity      SessionIdentity
	ParentID      string
	InvalidParent bool
}

type SessionEvent struct {
	Identity             SessionIdentity
	TimestampMS          int64
	RequestID            string
	AnalyticsModel       string
	RequestedModel       string
	BillingModel         string
	Provider             string
	RawProvider          string
	RawProviderOversized bool
	Credential           string
	AuthFile             string
	AuthIndex            string
	AuthLabel            string
	Account              string
	ClientCategory       string
	ServiceTier          string
	Failed         bool
	TotalTokens    int64
	InputTokens    int64
	OutputTokens   int64
	Reasoning      int64
	CachedTokens   int64
	CacheRead      int64
	CacheCreation  int64
	CacheHitTokens int64
	CacheHitInput  int64
}

func SessionEventWatermarkTx(ctx context.Context, tx *sql.Tx) (int64, error) {
	var watermark int64
	err := tx.QueryRowContext(ctx, `select coalesce(max(id), 0) from usage_events`).Scan(&watermark)
	return watermark, err
}

// StreamSessionEventsTx enumerates matched requests once in stable time/row-ID
// order, without materializing headers, bodies, request IDs or upstream secrets.
func StreamSessionEventsTx(ctx context.Context, tx *sql.Tx, filter AnalyticsFilter, watermark int64, visit func(SessionEvent) error) error {
	wantedClientCategories := normalizeLowerFilterValues(filter.ClientCategories)
	var wantedClientSet map[string]struct{}
	sqlFilter := filter
	if len(wantedClientCategories) > 0 {
		wantedClientSet = make(map[string]struct{}, len(wantedClientCategories))
		for _, cat := range wantedClientCategories {
			wantedClientSet[cat] = struct{}{}
		}
		sqlFilter.ClientCategories = nil
	}
	where, args := analyticsWhere(sqlFilter)
	_, wantsUnknown := wantedClientSet["unknown"]
	if len(wantedClientCategories) > 0 && !wantsUnknown {
		// Include blank stored client_category rows so read-time User-Agent fallback
		// classification remains consistent with client_category filters without
		// mutating historical rows. When filtering for "unknown", skip SQL pre-filtering
		// so non-canonical legacy values classify identically to unfiltered queries.
		clause := "(trim(coalesce(client_category, '')) = '' or lower(trim(client_category)) in (select value from json_each(?)))"
		if where == "" {
			where = "where " + clause
		} else {
			where += " and " + clause
		}
		args = append(args, encodeJSONFilterValues(wantedClientCategories))
	}
	if where == "" {
		where = "where 1=1"
	}
	query := sessionEventSelectSQL(false) + ` from usage_events ` + where + ` and id <= ? order by timestamp_ms, id limit ?`
	rows, err := tx.QueryContext(ctx, query, append(args, watermark, maxSessionWindowRows+1)...)
	if err != nil {
		return err
	}
	defer rows.Close()

	var oversizedIdentityBytes int
	count := 0
	_, err = scanSessionEventRows(rows, wantedClientSet, false, &count, &oversizedIdentityBytes, func(_ int64, event SessionEvent) error {
		return visit(event)
	})
	return err
}

func sessionEventSelectSQL(includeRowID bool) string {
	analyticsModel := usageidentity.SQLRequestAnalyticsModelExpression("model", "requested_model")
	requestedModel := usageidentity.SQLEffectiveRequestedModelExpression("model", "requested_model")
	rawProviderExpr := "coalesce(nullif(trim(auth_provider_snapshot), ''), trim(coalesce(provider, '')), '')"
	normProviderExpr := NormalizedEventProviderSQL("")
	boundedProviderSQL := fmt.Sprintf(
		"case when length(cast(%s as blob)) <= %d then %s else '' end",
		normProviderExpr, maxSessionDisplayFieldBytes, normProviderExpr,
	)
	boundedRawProviderSQL := fmt.Sprintf(
		"case when length(cast(%s as blob)) <= %d then %s else '' end",
		rawProviderExpr, maxSessionDisplayFieldBytes, rawProviderExpr,
	)
	rawProviderOversizedSQL := fmt.Sprintf(
		"length(cast(%s as blob)) > %d",
		rawProviderExpr, maxSessionDisplayFieldBytes,
	)
	// Stream exact bounded identity bytes (up to maxSessionIdentityFieldBytes) for
	// per-row SHA-256 grouping without CTE materialization or SQLite sorting; rows
	// exceeding the field cap trigger ErrSessionScanBudget before scanning the value.
	providerKeySQL := fmt.Sprintf(
		"case when length(cast(%s as blob)) <= %d and length(cast(%s as blob)) <= %d then 'n:' || %s when length(cast(%s as blob)) <= %d then 'r:' || %s else '' end",
		rawProviderExpr, maxSessionDisplayFieldBytes, normProviderExpr, maxSessionDisplayFieldBytes, normProviderExpr,
		rawProviderExpr, maxSessionIdentityFieldBytes, rawProviderExpr,
	)
	authFileKeySQL := fmt.Sprintf(
		"case when length(cast(trim(coalesce(auth_file_snapshot, '')) as blob)) <= %d then trim(coalesce(auth_file_snapshot, '')) else '' end",
		maxSessionIdentityFieldBytes,
	)
	authIndexKeySQL := fmt.Sprintf(
		"case when length(cast(trim(coalesce(auth_index, '')) as blob)) <= %d then trim(coalesce(auth_index, '')) else '' end",
		maxSessionIdentityFieldBytes,
	)
	identityOverCapSQL := fmt.Sprintf(
		"((trim(coalesce(auth_file_snapshot, '')) <> '' or trim(coalesce(auth_index, '')) <> '' or length(cast(trim(coalesce(auth_label_snapshot, '')) as blob)) between 1 and %d or length(cast(trim(coalesce(account_snapshot, '')) as blob)) between 1 and %d) and (length(cast(%s as blob)) > %d or length(cast(trim(coalesce(auth_file_snapshot, '')) as blob)) > %d or length(cast(trim(coalesce(auth_index, '')) as blob)) > %d))",
		maxSessionDisplayFieldBytes, maxSessionDisplayFieldBytes,
		rawProviderExpr, maxSessionIdentityFieldBytes,
		maxSessionIdentityFieldBytes, maxSessionIdentityFieldBytes,
	)
	prefix := "select "
	if includeRowID {
		prefix = "select id, "
	}
	return fmt.Sprintf(`%stimestamp_ms,
		case when length(cast(api_key_hash as blob)) <= 128 then api_key_hash end,
		case when length(cast(session_id as blob)) <= %d then session_id end,
		case when length(cast(trim(coalesce(request_id, '')) as blob)) between 1 and 192 then trim(request_id) else '' end,
		%s, %s, coalesce(nullif(resolved_model, ''), %s),
		%s, %s, %s,
		%s, %s, %s, %s,
		case when length(cast(trim(auth_file_snapshot) as blob)) between 1 and %d then trim(auth_file_snapshot) else '' end,
		case when length(cast(trim(auth_index) as blob)) between 1 and 128 then trim(auth_index) else '' end,
		case when length(cast(trim(auth_label_snapshot) as blob)) between 1 and %d then trim(auth_label_snapshot) else '' end,
		case when length(cast(trim(account_snapshot) as blob)) between 1 and %d then trim(account_snapshot) else '' end,
		coalesce(client_category, ''),
		case when trim(coalesce(client_category, '')) = '' then substr(coalesce(user_agent, ''), 1, %d) else '' end,
		coalesce(service_tier, ''), failed != 0,
		coalesce(total_tokens, 0), coalesce(normalized_total_input_tokens, input_tokens, 0),
		coalesce(output_tokens, 0), coalesce(reasoning_tokens, 0),
		coalesce(cached_tokens, 0), coalesce(cache_tokens, 0),
		coalesce(cache_read_tokens, 0), coalesce(cache_creation_tokens, 0),
		normalized_cache_read_tokens`,
		prefix,
		maxSessionIDBytes, analyticsModel, requestedModel, analyticsModel,
		boundedProviderSQL, boundedRawProviderSQL, rawProviderOversizedSQL,
		providerKeySQL, authFileKeySQL, authIndexKeySQL, identityOverCapSQL,
		maxSessionDisplayFieldBytes, maxSessionDisplayFieldBytes, maxSessionDisplayFieldBytes,
		maxSessionUserAgentChars)
}

func scanSessionEventRows(
	rows *sql.Rows,
	wantedClientSet map[string]struct{},
	includeRowID bool,
	count *int,
	oversizedIdentityBytes *int,
	visit func(rowID int64, event SessionEvent) error,
) (int, error) {
	scanned := 0
	for rows.Next() {
		if *count == maxSessionWindowRows {
			return scanned, ErrSessionScanBudget
		}
		*count++
		scanned++
		var rowID int64
		var event SessionEvent
		var digest, sessionID sql.NullString
		var providerKey, authFileKey, authIndexKey string
		var identityOverCap bool
		var rawCategory, rawUserAgent string
		var cached, cache int64
		var normalizedRead sql.NullInt64
		dests := make([]any, 0, 31)
		if includeRowID {
			dests = append(dests, &rowID)
		}
		dests = append(dests,
			&event.TimestampMS, &digest, &sessionID, &event.RequestID,
			&event.AnalyticsModel, &event.RequestedModel, &event.BillingModel,
			&event.Provider, &event.RawProvider, &event.RawProviderOversized,
			&providerKey, &authFileKey, &authIndexKey, &identityOverCap,
			&event.AuthFile, &event.AuthIndex, &event.AuthLabel, &event.Account,
			&rawCategory, &rawUserAgent, &event.ServiceTier, &event.Failed,
			&event.TotalTokens, &event.InputTokens, &event.OutputTokens, &event.Reasoning,
			&cached, &cache, &event.CacheRead, &event.CacheCreation, &normalizedRead,
		)
		if err := rows.Scan(dests...); err != nil {
			return scanned, err
		}
		if identityOverCap {
			return scanned, ErrSessionScanBudget
		}
		if len(providerKey) > maxSessionDisplayFieldBytes+2 || len(authFileKey) > 512 || len(authIndexKey) > 512 {
			*oversizedIdentityBytes += len(providerKey) + len(authFileKey) + len(authIndexKey)
			if *oversizedIdentityBytes > maxSessionOversizedIdentityBytes {
				return scanned, ErrSessionScanBudget
			}
		}
		event.Credential = sessionEventCredentialDigest(providerKey, authFileKey, authIndexKey, event.AuthLabel, event.Account)
		event.ClientCategory = usage.NormalizeClientCategory(rawCategory)
		if event.ClientCategory == "" && strings.TrimSpace(rawCategory) == "" && strings.TrimSpace(rawUserAgent) != "" {
			event.ClientCategory = usage.ClassifyUserAgent(rawUserAgent)
		}
		if len(wantedClientSet) > 0 {
			effective := event.ClientCategory
			if effective == "" {
				effective = "unknown"
			}
			if _, ok := wantedClientSet[effective]; !ok {
				continue
			}
		}
		event.Identity = strictSessionIdentity(digest.String, sessionID.String)
		event.CachedTokens = usage.CompatibleCachedTokens(cached, cache, event.CacheRead, event.CacheCreation)
		// The normalized bucket already includes compatible legacy cached tokens.
		cacheHitLegacy, cacheHitRead := event.CachedTokens, event.CacheRead
		if normalizedRead.Valid {
			cacheHitLegacy, cacheHitRead = 0, normalizedRead.Int64
		}
		event.CacheHitTokens, event.CacheHitInput = usage.CacheHitTotals(event.BillingModel, event.InputTokens, cacheHitLegacy, cacheHitRead, event.CacheCreation)
		if err := visit(rowID, event); err != nil {
			return scanned, err
		}
	}
	return scanned, rows.Err()
}

// StreamSessionTreeFullRetentionTx discovers all retained transitive descendants
// of root under the same KeyDigest up to watermark, verifies their full ancestry
// edges, and streams all retained events for that session tree in ascending
// (timestamp_ms, id) order.
func StreamSessionTreeFullRetentionTx(
	ctx context.Context,
	tx *sql.Tx,
	watermark int64,
	root SessionIdentity,
	visitEdge func(SessionEdge) error,
	visitEvent func(SessionEvent) error,
) error {
	root = strictSessionIdentity(root.KeyDigest, root.SessionID)
	if root == (SessionIdentity{}) {
		return nil
	}
	var ancestorIndexed, parentIndexed bool
	if err := tx.QueryRowContext(ctx, `select
		exists(select 1 from sqlite_master where type = 'index' and tbl_name = 'usage_events' and name = ?),
		exists(select 1 from sqlite_master where type = 'index' and tbl_name = 'usage_events' and name = ?)`,
		sessionAncestorIndex, sessionParentIndex).Scan(&ancestorIndexed, &parentIndexed); err != nil {
		return err
	}

	var childrenFallback map[SessionIdentity][]SessionIdentity
	if !parentIndexed || !ancestorIndexed {
		var tooLarge bool
		if err := tx.QueryRowContext(ctx, `select exists(select 1 from usage_events not indexed
			where id <= ? limit 1 offset ?)`, watermark, maxUnindexedSessionRows).Scan(&tooLarge); err != nil {
			return err
		}
		if tooLarge {
			return ErrSessionAncestorIndexUnavailable
		}
		if !parentIndexed {
			var err error
			childrenFallback, err = loadSessionChildrenFallback(ctx, tx, watermark, root.KeyDigest)
			if err != nil {
				return err
			}
		}
	}

	// Step 1: BFS transitive descendant discovery within root.KeyDigest.
	seen := map[SessionIdentity]struct{}{root: {}}
	pending := []SessionIdentity{root}
	treeIDs := []SessionIdentity{root}
	rowBudget := maxSessionAncestorRows
	enqueue := func(child SessionIdentity) error {
		child = strictSessionIdentity(child.KeyDigest, child.SessionID)
		if child == (SessionIdentity{}) || child.KeyDigest != root.KeyDigest {
			return nil
		}
		if _, ok := seen[child]; ok {
			return nil
		}
		if len(seen) == maxSessionAncestorIdentities {
			return ErrSessionScanBudget
		}
		seen[child] = struct{}{}
		pending = append(pending, child)
		treeIDs = append(treeIDs, child)
		return nil
	}
	for len(pending) != 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		batch := pending[:min(len(pending), sessionAncestorBatchSize)]
		pending = pending[len(batch):]
		if parentIndexed {
			if err := streamSessionChildrenBatch(ctx, tx, watermark, batch, &rowBudget, enqueue); err != nil {
				return err
			}
			continue
		}
		for _, parent := range batch {
			for _, child := range childrenFallback[parent] {
				if rowBudget == 0 {
					return ErrSessionScanBudget
				}
				rowBudget--
				if err := enqueue(child); err != nil {
					return err
				}
			}
		}
	}

	// Step 2: Load complete ancestry edges for all discovered tree nodes so
	// multi-parent / cross-root / cycle anomalies match window semantics.
	if err := StreamSessionAncestorEdgesTx(ctx, tx, watermark, treeIDs, visitEdge); err != nil {
		return err
	}

	// Step 3: Stream all retained events for treeIDs up to watermark without
	// buffering unbounded text payloads across multi-batch reads.
	var count, oversizedIdentityBytes int
	if !ancestorIndexed {
		return streamSessionTreeEventsFallback(ctx, tx, watermark, root.KeyDigest, seen, &count, &oversizedIdentityBytes, visitEvent)
	}
	// Collect bounded (rowID, timestampMS) headers first (16B/row) for all indexed
	// trees, sort chronologically, then hydrate full events in small bounded ID chunks
	// so uncapped model/tier text never drives large sort buffers before byte budgeting.
	type eventRef struct {
		rowID       int64
		timestampMS int64
	}
	refs := make([]eventRef, 0, 256)
	for start := 0; start < len(treeIDs); start += sessionAncestorBatchSize {
		if err := ctx.Err(); err != nil {
			return err
		}
		batch := treeIDs[start:min(start+sessionAncestorBatchSize, len(treeIDs))]
		remaining := maxSessionWindowRows - len(refs)
		if remaining < 0 {
			return ErrSessionScanBudget
		}
		query := `with targets(key_digest, sid) as (values ` + strings.Repeat(`(?,?),`, len(batch)-1) + `(?,?))
			select id, timestamp_ms
			from targets cross join usage_events indexed by ` + sessionAncestorIndex + `
			where ` + sessionKeySQL + ` = targets.key_digest and ` + sessionIDSQL + ` = targets.sid
			and ` + sessionIndexPredicateSQL + ` and id <= ? limit ?`
		args := make([]any, 0, 2*len(batch)+2)
		for _, id := range batch {
			args = append(args, id.KeyDigest, id.SessionID)
		}
		args = append(args, watermark, remaining+1)
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			if len(refs) == maxSessionWindowRows {
				rows.Close()
				return ErrSessionScanBudget
			}
			var ref eventRef
			if err := rows.Scan(&ref.rowID, &ref.timestampMS); err != nil {
				rows.Close()
				return err
			}
			refs = append(refs, ref)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
	}
	slices.SortFunc(refs, func(a, b eventRef) int {
		if n := cmp.Compare(a.timestampMS, b.timestampMS); n != 0 {
			return n
		}
		return cmp.Compare(a.rowID, b.rowID)
	})
	orderedIDs := make([]int64, len(refs))
	for i, ref := range refs {
		orderedIDs[i] = ref.rowID
	}
	return streamSessionEventsByIDs(ctx, tx, orderedIDs, &count, &oversizedIdentityBytes, visitEvent)
}

func streamSessionChildrenBatch(
	ctx context.Context,
	tx *sql.Tx,
	watermark int64,
	batch []SessionIdentity,
	rowBudget *int,
	visit func(SessionIdentity) error,
) error {
	query := `with parents(key_digest, pid) as (values ` + strings.Repeat(`(?,?),`, len(batch)-1) + `(?,?))
		select parents.key_digest, ` + sessionIDSQL + `
		from parents cross join usage_events indexed by ` + sessionParentIndex + `
		where ` + sessionKeySQL + ` = parents.key_digest and ` + sessionParentIDSQL + ` = parents.pid
		and ` + sessionParentIndexPredicateSQL + ` and id <= ? limit ?`
	args := make([]any, 0, 2*len(batch)+2)
	for _, id := range batch {
		args = append(args, id.KeyDigest, id.SessionID)
	}
	args = append(args, watermark, *rowBudget+1)
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if *rowBudget == 0 {
			return ErrSessionScanBudget
		}
		*rowBudget--
		var keyDigest, childID string
		if err := rows.Scan(&keyDigest, &childID); err != nil {
			return err
		}
		if err := visit(SessionIdentity{KeyDigest: keyDigest, SessionID: childID}); err != nil {
			return err
		}
	}
	return rows.Err()
}

func loadSessionChildrenFallback(ctx context.Context, tx *sql.Tx, watermark int64, keyDigest string) (map[SessionIdentity][]SessionIdentity, error) {
	rows, err := tx.QueryContext(ctx, `select api_key_hash, session_id, parent_session_id
		from usage_events not indexed where id <= ? and `+sessionParentIndexPredicateSQL, watermark)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	children := make(map[SessionIdentity][]SessionIdentity)
	for rows.Next() {
		var rawKey, childID, parentID string
		if err := rows.Scan(&rawKey, &childID, &parentID); err != nil {
			return nil, err
		}
		child := strictSessionIdentity(rawKey, childID)
		if child == (SessionIdentity{}) || child.KeyDigest != keyDigest {
			continue
		}
		parent := strictSessionIdentity(child.KeyDigest, parentID)
		if parent == (SessionIdentity{}) {
			continue
		}
		children[parent] = append(children[parent], child)
	}
	return children, rows.Err()
}

const sessionHydrateChunkSize = 256

func streamSessionEventsByIDs(
	ctx context.Context,
	tx *sql.Tx,
	orderedIDs []int64,
	count *int,
	oversizedIdentityBytes *int,
	visit func(SessionEvent) error,
) error {
	// Hydrate in tiny PK micro-chunks without SQLite ORDER BY payload sorting,
	// then emit strictly in the precomputed chronological header order.
	for start := 0; start < len(orderedIDs); start += sessionHydrateChunkSize {
		if err := ctx.Err(); err != nil {
			return err
		}
		chunk := orderedIDs[start:min(start+sessionHydrateChunkSize, len(orderedIDs))]
		query := sessionEventSelectSQL(true) +
			` from usage_events where id in (` + strings.Repeat(`?,`, len(chunk)-1) + `?)`
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		byID := make(map[int64]SessionEvent, len(chunk))
		_, scanErr := scanSessionEventRows(rows, nil, true, count, oversizedIdentityBytes, func(rowID int64, event SessionEvent) error {
			byID[rowID] = event
			return nil
		})
		rows.Close()
		if scanErr != nil {
			return scanErr
		}
		for _, rowID := range chunk {
			event, ok := byID[rowID]
			if !ok {
				continue
			}
			if err := visit(event); err != nil {
				return err
			}
		}
	}
	return nil
}

func streamSessionTreeEventsFallback(
	ctx context.Context,
	tx *sql.Tx,
	watermark int64,
	keyDigest string,
	seen map[SessionIdentity]struct{},
	count *int,
	oversizedIdentityBytes *int,
	visit func(SessionEvent) error,
) error {
	// Filter by keyDigest and tree membership before hydrating metadata so
	// oversized rows from unrelated keys or sessions cannot fail a valid tree.
	query := `select id, ` + sessionIDSQL + ` from usage_events not indexed
		where id <= ? and ` + sessionKeySQL + ` = ? and ` + sessionIndexPredicateSQL + `
		order by timestamp_ms, id`
	rows, err := tx.QueryContext(ctx, query, watermark, keyDigest)
	if err != nil {
		return err
	}
	orderedIDs := make([]int64, 0, 64)
	for rows.Next() {
		var rowID int64
		var sid string
		if err := rows.Scan(&rowID, &sid); err != nil {
			rows.Close()
			return err
		}
		if _, ok := seen[SessionIdentity{KeyDigest: keyDigest, SessionID: sid}]; !ok {
			continue
		}
		if len(orderedIDs) == maxSessionWindowRows {
			rows.Close()
			return ErrSessionScanBudget
		}
		orderedIDs = append(orderedIDs, rowID)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	return streamSessionEventsByIDs(ctx, tx, orderedIDs, count, oversizedIdentityBytes, visit)
}

// StreamSessionAncestorEdgesTx visits each observed declaration for the seeds
// and their transitive parents under the same client Key and row watermark.
// It does not apply the activity window or other activity filters. Repeated
// declarations may be emitted; each identity is looked up only once. The
// caller must discard visited edges if this call returns an error.
func StreamSessionAncestorEdgesTx(ctx context.Context, tx *sql.Tx, watermark int64, seeds []SessionIdentity, visit func(SessionEdge) error) error {
	return streamSessionAncestorEdgesTx(ctx, tx, watermark, seeds, maxSessionAncestorRows, visit)
}

func streamSessionAncestorEdgesTx(ctx context.Context, tx *sql.Tx, watermark int64, seeds []SessionIdentity, rowBudget int, visit func(SessionEdge) error) error {
	var pending []SessionIdentity
	seen := make(map[SessionIdentity]struct{})
	enqueue := func(identity SessionIdentity) error {
		if _, ok := seen[identity]; ok {
			return nil
		}
		if len(seen) == maxSessionAncestorIdentities {
			return ErrSessionScanBudget
		}
		seen[identity] = struct{}{}
		pending = append(pending, identity)
		return nil
	}
	for _, seed := range seeds {
		if id := strictSessionIdentity(seed.KeyDigest, seed.SessionID); id != (SessionIdentity{}) {
			if err := enqueue(id); err != nil {
				return err
			}
		}
	}
	if len(pending) == 0 {
		return nil
	}

	var indexed bool
	if err := tx.QueryRowContext(ctx, `select exists(select 1 from sqlite_master
		where type = 'index' and tbl_name = 'usage_events' and name = ?)`, sessionAncestorIndex).Scan(&indexed); err != nil {
		return err
	}
	var fallback map[SessionIdentity][]SessionEdge
	if !indexed {
		keys := make(map[string]struct{})
		for _, seed := range pending {
			keys[seed.KeyDigest] = struct{}{}
		}
		var err error
		fallback, err = loadSessionAncestorFallback(ctx, tx, watermark, keys)
		if err != nil {
			return err
		}
	}

	for len(pending) != 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		batch := pending[:min(len(pending), sessionAncestorBatchSize)]
		pending = pending[len(batch):]
		accept := func(edge SessionEdge) error {
			if rowBudget == 0 {
				return ErrSessionScanBudget
			}
			rowBudget--
			if !edge.InvalidParent && edge.ParentID != "" {
				if err := enqueue(SessionIdentity{KeyDigest: edge.Identity.KeyDigest, SessionID: edge.ParentID}); err != nil {
					return err
				}
			}
			return visit(edge)
		}
		if indexed {
			if err := streamSessionAncestorBatch(ctx, tx, watermark, batch, rowBudget+1, accept); err != nil {
				return err
			}
			continue
		}
		for _, identity := range batch {
			for _, edge := range fallback[identity] {
				if err := accept(edge); err != nil {
					return err
				}
			}
		}
	}
	return ctx.Err()
}

const sessionParentColumnsSQL = `case when length(cast(parent_session_id as blob)) <= 512 then parent_session_id end,
	coalesce(length(cast(parent_session_id as blob)) > 512, 0)`

func sessionAncestorBatchQuery(size int) string {
	// Keep the tuples on the outside and require the lookup index: a plan
	// that scans unrelated retained rows does not satisfy the work bound.
	return `with seeds(key_digest, sid) as (values ` + strings.Repeat(`(?,?),`, size-1) + `(?,?))
		select seeds.key_digest, seeds.sid, ` + sessionParentColumnsSQL + `
		from seeds cross join usage_events indexed by ` + sessionAncestorIndex + `
		where ` + sessionKeySQL + ` = seeds.key_digest and ` + sessionIDSQL + ` = seeds.sid
		and ` + sessionIndexPredicateSQL + ` and id <= ? limit ?`
}

func streamSessionAncestorBatch(ctx context.Context, tx *sql.Tx, watermark int64, batch []SessionIdentity, limit int, visit func(SessionEdge) error) error {
	args := make([]any, 0, 2*len(batch)+2)
	for _, id := range batch {
		args = append(args, id.KeyDigest, id.SessionID)
	}
	rows, err := tx.QueryContext(ctx, sessionAncestorBatchQuery(len(batch)), append(args, watermark, limit)...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		edge, err := scanSessionEdge(rows)
		if err != nil {
			return err
		}
		if err := visit(edge); err != nil {
			return err
		}
	}
	return rows.Err()
}

func loadSessionAncestorFallback(ctx context.Context, tx *sql.Tx, watermark int64, keys map[string]struct{}) (map[SessionIdentity][]SessionEdge, error) {
	// Probe at most maxUnindexedSessionRows+1 PK entries in this snapshot.
	// A global fallback limit is not a selected-ancestry budget failure.
	var tooLarge bool
	if err := tx.QueryRowContext(ctx, `select exists(select 1 from usage_events not indexed
		where id <= ? limit 1 offset ?)`, watermark, maxUnindexedSessionRows).Scan(&tooLarge); err != nil {
		return nil, err
	}
	if tooLarge {
		return nil, ErrSessionAncestorIndexUnavailable
	}
	rows, err := tx.QueryContext(ctx, `select api_key_hash, session_id, `+sessionParentColumnsSQL+`
		from usage_events not indexed where id <= ? and `+sessionIndexPredicateSQL, watermark)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	edges := make(map[SessionIdentity][]SessionEdge)
	for rows.Next() {
		edge, err := scanSessionEdge(rows)
		if err != nil {
			return nil, err
		}
		edge.Identity = strictSessionIdentity(edge.Identity.KeyDigest, edge.Identity.SessionID)
		if _, selected := keys[edge.Identity.KeyDigest]; selected {
			edges[edge.Identity] = append(edges[edge.Identity], edge)
		}
	}
	return edges, rows.Err()
}

func scanSessionEdge(rows *sql.Rows) (SessionEdge, error) {
	var parentID sql.NullString
	var edge SessionEdge
	if err := rows.Scan(&edge.Identity.KeyDigest, &edge.Identity.SessionID, &parentID, &edge.InvalidParent); err != nil {
		return SessionEdge{}, err
	}
	if strings.TrimSpace(parentID.String) != "" {
		edge.ParentID = parentID.String
	}
	return edge, nil
}

func strictSessionIdentity(digest, sessionID string) SessionIdentity {
	digest = strings.ToLower(strings.TrimSpace(digest))
	if !usage.IsCanonicalSHA256Hex(digest) || strings.TrimSpace(sessionID) == "" || len(sessionID) > maxSessionIDBytes {
		return SessionIdentity{}
	}
	// Keep session IDs byte-exact; only the digest is normalized.
	return SessionIdentity{KeyDigest: digest, SessionID: sessionID}
}

func sessionEventCredentialDigest(providerKey, authFileKey, authIndexKey, authLabel, account string) string {
	provID := strings.TrimSpace(providerKey)
	fileID := strings.TrimSpace(authFileKey)
	indexID := strings.TrimSpace(authIndexKey)
	labelID := strings.TrimSpace(authLabel)
	accountID := strings.TrimSpace(account)
	if fileID == "" && indexID == "" && labelID == "" && accountID == "" {
		return ""
	}
	h := sha256.New()
	writePart := func(tag, value string) {
		var n [4]byte
		binary.LittleEndian.PutUint32(n[:], uint32(len(value)))
		_, _ = h.Write([]byte(tag))
		_, _ = h.Write(n[:])
		_, _ = h.Write([]byte(value))
	}
	writePart("p", provID)
	if fileID != "" || indexID != "" {
		writePart("f", fileID)
		writePart("i", indexID)
	} else {
		writePart("l", labelID)
		writePart("a", accountID)
	}
	var sum [sha256.Size]byte
	return "cred:" + base64.RawURLEncoding.EncodeToString(h.Sum(sum[:0]))
}
