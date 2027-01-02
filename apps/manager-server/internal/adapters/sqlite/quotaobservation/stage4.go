package quotaobservation

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	ports "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/ports/quotaobservation"
)

const keyChunkSize = 500

// HasArchiveDeletedCoverageTx reports whether usage_archive_deleted_coverage_daily
// records any purged raw events overlapping [startMS, endMS).
func HasArchiveDeletedCoverageTx(ctx context.Context, tx *sql.Tx, startMS, endMS int64) (bool, error) {
	if endMS <= startMS {
		return false, nil
	}
	var deleted bool
	err := tx.QueryRowContext(ctx, `select exists (
		select 1 from usage_archive_deleted_coverage_daily
		where deleted_event_count > 0 and max_timestamp_ms >= ? and min_timestamp_ms < ?
	)`, startMS, endMS).Scan(&deleted)
	if err != nil {
		return false, err
	}
	return deleted, nil
}

// ObserveModelTx observes usage for one canonical API key optionally filtered to
// a canonical requested model selector.
func ObserveModelTx(ctx context.Context, tx *sql.Tx, id identity.APIKeyID, metric resourcepolicy.Metric, modelSelector string, highWater, start, cappedEnd int64) (ports.Observation, error) {
	return observeMemberScopesTx(ctx, tx, apiKeyIDsToScopes([]identity.APIKeyID{id}), metric, modelSelector, highWater, start, cappedEnd, true)
}

func uniqueAPIKeyIDs(ids []identity.APIKeyID) []identity.APIKeyID {
	if len(ids) == 0 {
		return nil
	}
	seen := make(map[identity.APIKeyID]struct{}, len(ids))
	out := make([]identity.APIKeyID, 0, len(ids))
	for _, id := range ids {
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

func placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.Repeat("?,", n-1) + "?"
}

// MemberScope constrains usage observation for one canonical API key to an
// optional half-open timestamp interval [StartMS, EndMS). Zero or negative
// StartMS/EndMS leaves that bound unconstrained (inheriting the query window).
type MemberScope struct {
	APIKeyID identity.APIKeyID
	StartMS  int64
	EndMS    int64
}

func apiKeyIDsToScopes(ids []identity.APIKeyID) []MemberScope {
	if len(ids) == 0 {
		return nil
	}
	scopes := make([]MemberScope, 0, len(ids))
	for _, id := range ids {
		if id == "" {
			continue
		}
		scopes = append(scopes, MemberScope{APIKeyID: id})
	}
	return scopes
}

type effectiveTimeRange struct {
	hasStart bool
	startMS  int64
	hasEnd   bool
	endMS    int64
}

func (r effectiveTimeRange) contains(ts int64) bool {
	if r.hasStart && ts < r.startMS {
		return false
	}
	if r.hasEnd && ts >= r.endMS {
		return false
	}
	return true
}

type boundedMemberScope struct {
	apiKeyID identity.APIKeyID
	bounds   effectiveTimeRange
}

type normalizedScopes struct {
	unboundedKeys []identity.APIKeyID
	bounded       []boundedMemberScope
	scopesByKey   map[identity.APIKeyID][]effectiveTimeRange
	allKeys       []identity.APIKeyID
}

func normalizeMemberScopes(scopes []MemberScope, hasWindow bool, winStart, winEnd int64) normalizedScopes {
	if len(scopes) == 0 || (hasWindow && winEnd <= winStart) {
		return normalizedScopes{}
	}
	unboundedSet := make(map[identity.APIKeyID]struct{})
	var unboundedKeys []identity.APIKeyID
	var rawBounded []boundedMemberScope

	for _, s := range scopes {
		if s.APIKeyID == "" {
			continue
		}
		var r effectiveTimeRange
		if hasWindow {
			r.hasStart = true
			r.startMS = winStart
			if s.StartMS > 0 && s.StartMS > r.startMS {
				r.startMS = s.StartMS
			}
			r.hasEnd = true
			r.endMS = winEnd
			if s.EndMS > 0 && s.EndMS < r.endMS {
				r.endMS = s.EndMS
			}
			if r.endMS <= r.startMS {
				continue
			}
			if r.startMS == winStart && r.endMS == winEnd {
				if _, seen := unboundedSet[s.APIKeyID]; !seen {
					unboundedSet[s.APIKeyID] = struct{}{}
					unboundedKeys = append(unboundedKeys, s.APIKeyID)
				}
				continue
			}
		} else {
			if s.StartMS > 0 {
				r.hasStart = true
				r.startMS = s.StartMS
			}
			if s.EndMS > 0 {
				r.hasEnd = true
				r.endMS = s.EndMS
			}
			if r.hasStart && r.hasEnd && r.endMS <= r.startMS {
				continue
			}
			if !r.hasStart && !r.hasEnd {
				if _, seen := unboundedSet[s.APIKeyID]; !seen {
					unboundedSet[s.APIKeyID] = struct{}{}
					unboundedKeys = append(unboundedKeys, s.APIKeyID)
				}
				continue
			}
		}
		rawBounded = append(rawBounded, boundedMemberScope{
			apiKeyID: s.APIKeyID,
			bounds:   r,
		})
	}

	scopesByKey := make(map[identity.APIKeyID][]effectiveTimeRange, len(unboundedKeys)+len(rawBounded))
	allKeySet := make(map[identity.APIKeyID]struct{}, len(unboundedKeys)+len(rawBounded))
	var allKeys []identity.APIKeyID

	fullRange := effectiveTimeRange{hasStart: hasWindow, startMS: winStart, hasEnd: hasWindow, endMS: winEnd}
	for _, k := range unboundedKeys {
		scopesByKey[k] = []effectiveTimeRange{fullRange}
		allKeySet[k] = struct{}{}
		allKeys = append(allKeys, k)
	}

	seenBounded := make(map[boundedMemberScope]struct{}, len(rawBounded))
	var bounded []boundedMemberScope
	for _, b := range rawBounded {
		if _, covered := unboundedSet[b.apiKeyID]; covered {
			continue
		}
		if _, dup := seenBounded[b]; dup {
			continue
		}
		seenBounded[b] = struct{}{}
		bounded = append(bounded, b)
		scopesByKey[b.apiKeyID] = append(scopesByKey[b.apiKeyID], b.bounds)
		if _, seen := allKeySet[b.apiKeyID]; !seen {
			allKeySet[b.apiKeyID] = struct{}{}
			allKeys = append(allKeys, b.apiKeyID)
		}
	}

	return normalizedScopes{
		unboundedKeys: unboundedKeys,
		bounded:       bounded,
		scopesByKey:   scopesByKey,
		allKeys:       allKeys,
	}
}

func (n normalizedScopes) empty() bool {
	return len(n.allKeys) == 0
}

func (n normalizedScopes) keyMatchesTS(id identity.APIKeyID, ts int64) bool {
	for _, r := range n.scopesByKey[id] {
		if r.contains(ts) {
			return true
		}
	}
	return false
}

func (n normalizedScopes) anyOwnerMatchesTS(owners map[identity.APIKeyID]struct{}, ts int64) bool {
	for owner := range owners {
		if n.keyMatchesTS(owner, ts) {
			return true
		}
	}
	return false
}

func isMissingOptionalTableError(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "no such table")
}

type secretHashOwnership struct {
	soleOwner      identity.APIKeyID
	owners         map[identity.APIKeyID]struct{}
	minRetiredAtMS int64
}

func loadSecretHashOwnershipTx(ctx context.Context, tx *sql.Tx, allKeys []identity.APIKeyID) (map[string]*secretHashOwnership, []string, error) {
	if len(allKeys) == 0 {
		return nil, nil, nil
	}
	hashSet := make(map[string]struct{})
	var hashes []string
	addHash := func(h string) {
		h = strings.TrimSpace(h)
		if h == "" {
			return
		}
		if _, seen := hashSet[h]; seen {
			return
		}
		hashSet[h] = struct{}{}
		hashes = append(hashes, h)
	}

	for offset := 0; offset < len(allKeys); offset += keyChunkSize {
		end := min(offset+keyChunkSize, len(allKeys))
		chunk := allKeys[offset:end]
		inClause := placeholders(len(chunk))
		args := make([]any, len(chunk))
		for i, k := range chunk {
			args[i] = k
		}
		queries := []string{
			fmt.Sprintf(`select distinct api_key_hash from gateway_api_key_source_bindings where api_key_id in (%s) and api_key_hash <> ''`, inClause),
			fmt.Sprintf(`select distinct secret_hash from fresh_client_api_key_secret_history where api_key_id in (%s) and secret_hash <> ''`, inClause),
			fmt.Sprintf(`select distinct secret_hash from fresh_client_api_keys where api_key_id in (%s) and secret_hash <> ''`, inClause),
		}
		for _, q := range queries {
			rows, err := tx.QueryContext(ctx, q, args...)
			if err != nil {
				if isMissingOptionalTableError(err) {
					continue
				}
				return nil, nil, err
			}
			for rows.Next() {
				var h string
				if err := rows.Scan(&h); err != nil {
					_ = rows.Close()
					return nil, nil, err
				}
				addHash(h)
			}
			if err := rows.Err(); err != nil {
				_ = rows.Close()
				return nil, nil, err
			}
			_ = rows.Close()
		}
	}

	if len(hashes) == 0 {
		return nil, nil, nil
	}
	slices.Sort(hashes)

	ownership := make(map[string]*secretHashOwnership, len(hashes))
	recordOwner := func(h string, id identity.APIKeyID, retiredAtMS int64) {
		h = strings.TrimSpace(h)
		if h == "" || id == "" {
			return
		}
		entry, ok := ownership[h]
		if !ok {
			entry = &secretHashOwnership{owners: make(map[identity.APIKeyID]struct{})}
			ownership[h] = entry
		}
		entry.owners[id] = struct{}{}
		if retiredAtMS > 0 && (entry.minRetiredAtMS == 0 || retiredAtMS < entry.minRetiredAtMS) {
			entry.minRetiredAtMS = retiredAtMS
		}
	}

	for offset := 0; offset < len(hashes); offset += keyChunkSize {
		end := min(offset+keyChunkSize, len(hashes))
		chunk := hashes[offset:end]
		inClause := placeholders(len(chunk))
		args := make([]any, len(chunk))
		for i, h := range chunk {
			args[i] = h
		}

		retiredQueries := []string{
			fmt.Sprintf(`select api_key_hash, api_key_id, coalesce(retired_at_ms, 0) from gateway_api_key_source_bindings where api_key_hash in (%s)`, inClause),
			fmt.Sprintf(`select secret_hash, api_key_id, retired_at_ms from fresh_client_api_key_secret_history where secret_hash in (%s)`, inClause),
		}
		for _, q := range retiredQueries {
			rows, err := tx.QueryContext(ctx, q, args...)
			if err != nil {
				if isMissingOptionalTableError(err) {
					continue
				}
				return nil, nil, err
			}
			for rows.Next() {
				var h string
				var id identity.APIKeyID
				var retiredMS int64
				if err := rows.Scan(&h, &id, &retiredMS); err != nil {
					_ = rows.Close()
					return nil, nil, err
				}
				recordOwner(h, id, retiredMS)
			}
			if err := rows.Err(); err != nil {
				_ = rows.Close()
				return nil, nil, err
			}
			_ = rows.Close()
		}

		activeQ := fmt.Sprintf(`select secret_hash, api_key_id from fresh_client_api_keys where secret_hash in (%s)`, inClause)
		rows, err := tx.QueryContext(ctx, activeQ, args...)
		if err != nil {
			if !isMissingOptionalTableError(err) {
				return nil, nil, err
			}
		} else {
			for rows.Next() {
				var h string
				var id identity.APIKeyID
				if err := rows.Scan(&h, &id); err != nil {
					_ = rows.Close()
					return nil, nil, err
				}
				recordOwner(h, id, 0)
			}
			if err := rows.Err(); err != nil {
				_ = rows.Close()
				return nil, nil, err
			}
			_ = rows.Close()
		}
	}

	for _, entry := range ownership {
		if len(entry.owners) == 1 {
			for sole := range entry.owners {
				entry.soleOwner = sole
			}
		}
	}
	return ownership, hashes, nil
}

// ObservePoolTx computes canonical request/token observations across a set of
// API key IDs (deduplicating by usage_events.id) with optional canonical
// modelSelector filtering.
func ObservePoolTx(ctx context.Context, tx *sql.Tx, apiKeyIDs []identity.APIKeyID, metric resourcepolicy.Metric, modelSelector string, highWater, start, cappedEnd int64) (ports.Observation, error) {
	return ObserveMemberScopesTx(ctx, tx, apiKeyIDsToScopes(apiKeyIDs), metric, modelSelector, highWater, start, cappedEnd)
}

// ObserveMemberScopesTx computes canonical request/token observations across
// MemberScopes (each optionally bounded to a membership interval [StartMS, EndMS)
// intersected with [start, cappedEnd)), deduplicating by usage_events.id.
// Post-retirement in-flight 'stale' events for a uniquely owned retired secret
// hash are attributed directly to their canonical key; 'ambiguous' or
// unattributable 'stale' events mark IdentityIncomplete so callers fail closed.
func ObserveMemberScopesTx(ctx context.Context, tx *sql.Tx, memberScopes []MemberScope, metric resourcepolicy.Metric, modelSelector string, highWater, start, cappedEnd int64) (ports.Observation, error) {
	return observeMemberScopesTx(ctx, tx, memberScopes, metric, modelSelector, highWater, start, cappedEnd, true)
}

func observeMemberScopesTx(ctx context.Context, tx *sql.Tx, memberScopes []MemberScope, metric resourcepolicy.Metric, modelSelector string, highWater, start, cappedEnd int64, includeStale bool) (ports.Observation, error) {
	norm := normalizeMemberScopes(memberScopes, true, start, cappedEnd)
	if norm.empty() {
		var zero int64
		return ports.Observation{TokenSum: &zero}, nil
	}

	result := ports.Observation{}
	var sum int64
	seenEvents := make(map[int64]struct{})
	sourceIncomplete := false

	accumulateEvent := func(eventID, tokens, failed int64, rawModel string) {
		if _, dup := seenEvents[eventID]; dup {
			return
		}
		seenEvents[eventID] = struct{}{}

		if modelSelector != "" {
			if strings.TrimSpace(rawModel) == "" {
				result.ModelIncomplete = true
				return
			}
			canonical, err := resourcepolicy.CanonicalizeRequestedModel(rawModel)
			if err != nil {
				result.ModelIncomplete = true
				return
			}
			if canonical != modelSelector {
				return
			}
		}

		if result.Count == math.MaxInt64 {
			result.Overflow = true
		} else {
			result.Count++
		}
		if metric == resourcepolicy.MetricToken {
			if tokens < 0 || failed == 0 && tokens == 0 || failed != 0 && failed != 1 {
				result.TokenIncomplete = true
			}
			if tokens >= 0 && !result.Overflow {
				if tokens > math.MaxInt64-sum {
					result.Overflow = true
				} else {
					sum += tokens
				}
			}
		}
	}

	gapCache := legacyGapCacheFromContext(ctx)
	if gapCache == nil {
		gapCache = &legacyGapVerifyCache{}
	}

	// 1. Unbounded member scopes (fast chunked path).
	for offset := 0; offset < len(norm.unboundedKeys); offset += keyChunkSize {
		end := min(offset+keyChunkSize, len(norm.unboundedKeys))
		chunk := norm.unboundedKeys[offset:end]
		inClause := placeholders(len(chunk))

		missingArgs := make([]any, 0, len(chunk)+3)
		for _, k := range chunk {
			missingArgs = append(missingArgs, k)
		}
		missingArgs = append(missingArgs, highWater, start, cappedEnd)

		var missingSource bool
		missingSQL := fmt.Sprintf(`select exists (
			select 1 from gateway_usage_identity_projection_v1 p
			left join usage_events u on u.id = p.usage_event_id
			where p.api_key_state = 'mapped' and p.api_key_id in (%s)
			and p.usage_event_id <= ? and p.evidence_timestamp_ms >= ?
			and p.evidence_timestamp_ms < ? and u.id is null
		)`, inClause)
		if err := tx.QueryRowContext(ctx, missingSQL, missingArgs...).Scan(&missingSource); err != nil {
			return ports.Observation{}, err
		}
		if missingSource {
			sourceIncomplete = true
		}
		if !sourceIncomplete {
			if err := verifyArchiveAndLegacyGapForKeysTx(ctx, tx, gapCache, chunk, highWater, true, start, true, cappedEnd); err != nil {
				if errors.Is(err, ErrSourceIncomplete) {
					sourceIncomplete = true
				} else {
					return ports.Observation{}, err
				}
			}
		}

		queryArgs := make([]any, 0, len(chunk)+3)
		for _, k := range chunk {
			queryArgs = append(queryArgs, k)
		}
		queryArgs = append(queryArgs, highWater, start, cappedEnd)

		querySQL := fmt.Sprintf(`select u.id, u.total_tokens, u.failed, coalesce(u.requested_model, '')
			from usage_events u
			join gateway_usage_identity_projection_v1 p on p.usage_event_id = u.id
			where p.api_key_state = 'mapped' and p.api_key_id in (%s)
			and u.id <= ? and u.timestamp_ms >= ? and u.timestamp_ms < ?`, inClause)
		rows, err := tx.QueryContext(ctx, querySQL, queryArgs...)
		if err != nil {
			return ports.Observation{}, err
		}
		for rows.Next() {
			var eventID, tokens, failed int64
			var rawModel string
			if err := rows.Scan(&eventID, &tokens, &failed, &rawModel); err != nil {
				_ = rows.Close()
				return ports.Observation{}, err
			}
			accumulateEvent(eventID, tokens, failed, rawModel)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return ports.Observation{}, err
		}
		_ = rows.Close()
	}

	// 2. Bounded historical membership intervals.
	for _, b := range norm.bounded {
		var missingSource bool
		if err := tx.QueryRowContext(ctx, `select exists (
			select 1 from gateway_usage_identity_projection_v1 p
			left join usage_events u on u.id = p.usage_event_id
			where p.api_key_state = 'mapped' and p.api_key_id = ?
			and p.usage_event_id <= ? and p.evidence_timestamp_ms >= ?
			and p.evidence_timestamp_ms < ? and u.id is null
		)`, b.apiKeyID, highWater, b.bounds.startMS, b.bounds.endMS).Scan(&missingSource); err != nil {
			return ports.Observation{}, err
		}
		if missingSource {
			sourceIncomplete = true
		}
		if !sourceIncomplete {
			if err := verifyArchiveAndLegacyGapForKeysTx(ctx, tx, gapCache, []identity.APIKeyID{b.apiKeyID}, highWater, true, b.bounds.startMS, true, b.bounds.endMS); err != nil {
				if errors.Is(err, ErrSourceIncomplete) {
					sourceIncomplete = true
				} else {
					return ports.Observation{}, err
				}
			}
		}

		rows, err := tx.QueryContext(ctx, `select u.id, u.total_tokens, u.failed, coalesce(u.requested_model, '')
			from usage_events u
			join gateway_usage_identity_projection_v1 p on p.usage_event_id = u.id
			where p.api_key_state = 'mapped' and p.api_key_id = ?
			and u.id <= ? and u.timestamp_ms >= ? and u.timestamp_ms < ?`,
			b.apiKeyID, highWater, b.bounds.startMS, b.bounds.endMS)
		if err != nil {
			return ports.Observation{}, err
		}
		for rows.Next() {
			var eventID, tokens, failed int64
			var rawModel string
			if err := rows.Scan(&eventID, &tokens, &failed, &rawModel); err != nil {
				_ = rows.Close()
				return ports.Observation{}, err
			}
			accumulateEvent(eventID, tokens, failed, rawModel)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return ports.Observation{}, err
		}
		_ = rows.Close()
	}

	if includeStale {
		// 3. Stale/ambiguous identity evidence on hashes associated with evaluated keys.
		ownership, hashes, err := loadSecretHashOwnershipTx(ctx, tx, norm.allKeys)
		if err != nil {
			return ports.Observation{}, err
		}
		for offset := 0; offset < len(hashes); offset += keyChunkSize {
			end := min(offset+keyChunkSize, len(hashes))
			chunk := hashes[offset:end]
			inClause := placeholders(len(chunk))
			args := make([]any, 0, len(chunk)+5)
			for _, h := range chunk {
				args = append(args, h)
			}
			args = append(args, highWater, start, cappedEnd, start, cappedEnd)

			querySQL := fmt.Sprintf(`select p.usage_event_id, p.api_key_state, p.api_key_source_hash, p.evidence_timestamp_ms,
			u.id, coalesce(u.timestamp_ms, 0), coalesce(u.total_tokens, 0), coalesce(u.failed, 0), coalesce(u.requested_model, '')
			from gateway_usage_identity_projection_v1 p
			left join usage_events u on u.id = p.usage_event_id
			where p.api_key_state in ('stale', 'ambiguous')
			and p.api_key_source_hash in (%s)
			and p.usage_event_id <= ?
			and (
				(u.id is null and p.evidence_timestamp_ms >= ? and p.evidence_timestamp_ms < ?)
				or (u.id is not null and u.timestamp_ms >= ? and u.timestamp_ms < ?)
			)`, inClause)
			rows, err := tx.QueryContext(ctx, querySQL, args...)
			if err != nil {
				return ports.Observation{}, err
			}
			for rows.Next() {
				var eventID int64
				var state, sourceHash string
				var evidenceTS int64
				var usageID sql.NullInt64
				var usageTS, tokens, failed int64
				var rawModel string
				if err := rows.Scan(&eventID, &state, &sourceHash, &evidenceTS, &usageID, &usageTS, &tokens, &failed, &rawModel); err != nil {
					_ = rows.Close()
					return ports.Observation{}, err
				}
				own := ownership[sourceHash]
				if own == nil {
					continue
				}
				evTS := evidenceTS
				if usageID.Valid {
					evTS = usageTS
				}
				if !norm.anyOwnerMatchesTS(own.owners, evTS) {
					continue
				}
				if state == "stale" && own.soleOwner != "" && own.minRetiredAtMS > 0 && evTS >= own.minRetiredAtMS {
					if !usageID.Valid {
						sourceIncomplete = true
						continue
					}
					accumulateEvent(eventID, tokens, failed, rawModel)
				} else {
					result.IdentityIncomplete = true
				}
			}
			if err := rows.Err(); err != nil {
				_ = rows.Close()
				return ports.Observation{}, err
			}
			_ = rows.Close()
		}
	}

	if !result.Overflow {
		result.TokenSum = &sum
	}
	if sourceIncomplete {
		return result, ErrSourceIncomplete
	}
	return result, nil
}

type rollingUsageEvent struct {
	id          int64
	timestampMS int64
	value       int64
}

// ComputeRollingRecoveryAtMSTx walks ordered (timestamp_ms, value) events in
// [start, cappedEnd) across apiKeyIDs (with optional canonical modelSelector)
// and computes the earliest deterministic timestamp `ts + durationMS` where
// dropping all events with `timestamp_ms <= ts` brings remaining usage
// strictly below limitValue.
func ComputeRollingRecoveryAtMSTx(ctx context.Context, tx *sql.Tx, apiKeyIDs []identity.APIKeyID, metric resourcepolicy.Metric, modelSelector string, limitValue int64, durationMS int64, highWater, start, cappedEnd int64) (int64, bool, error) {
	return ComputeRollingRecoveryForScopesTx(ctx, tx, apiKeyIDsToScopes(apiKeyIDs), metric, modelSelector, limitValue, durationMS, highWater, start, cappedEnd)
}

// ComputeRollingRecoveryForScopesTx is the interval-aware counterpart to
// ComputeRollingRecoveryAtMSTx, also accounting for attributable post-retirement
// in-flight 'stale' events and refusing deterministic recovery if identity
// evidence is incomplete.
func ComputeRollingRecoveryForScopesTx(ctx context.Context, tx *sql.Tx, memberScopes []MemberScope, metric resourcepolicy.Metric, modelSelector string, limitValue int64, durationMS int64, highWater, start, cappedEnd int64) (int64, bool, error) {
	norm := normalizeMemberScopes(memberScopes, true, start, cappedEnd)
	if norm.empty() || limitValue <= 0 || durationMS <= 0 {
		return 0, false, nil
	}
	seenEvents := make(map[int64]struct{})
	events := make([]rollingUsageEvent, 0, 64)

	recordEvent := func(eventID, tsMS, tokens, failed int64, rawModel string) bool {
		if _, dup := seenEvents[eventID]; dup {
			return true
		}
		seenEvents[eventID] = struct{}{}

		if modelSelector != "" {
			if strings.TrimSpace(rawModel) == "" {
				return false
			}
			canonical, err := resourcepolicy.CanonicalizeRequestedModel(rawModel)
			if err != nil {
				return false
			}
			if canonical != modelSelector {
				return true
			}
		}

		var val int64
		switch metric {
		case resourcepolicy.MetricRequest:
			val = 1
		case resourcepolicy.MetricToken:
			if tokens < 0 || failed == 0 && tokens == 0 || failed != 0 && failed != 1 {
				return false
			}
			val = tokens
		default:
			return false
		}
		events = append(events, rollingUsageEvent{
			id:          eventID,
			timestampMS: tsMS,
			value:       val,
		})
		return true
	}

	for offset := 0; offset < len(norm.unboundedKeys); offset += keyChunkSize {
		end := min(offset+keyChunkSize, len(norm.unboundedKeys))
		chunk := norm.unboundedKeys[offset:end]
		inClause := placeholders(len(chunk))
		missingArgs := make([]any, 0, len(chunk)+3)
		for _, k := range chunk {
			missingArgs = append(missingArgs, k)
		}
		missingArgs = append(missingArgs, highWater, start, cappedEnd)
		var missingSource bool
		missingSQL := fmt.Sprintf(`select exists (
			select 1 from gateway_usage_identity_projection_v1 p
			left join usage_events u on u.id = p.usage_event_id
			where p.api_key_state = 'mapped' and p.api_key_id in (%s)
			and p.usage_event_id <= ? and p.evidence_timestamp_ms >= ?
			and p.evidence_timestamp_ms < ? and u.id is null
		)`, inClause)
		if err := tx.QueryRowContext(ctx, missingSQL, missingArgs...).Scan(&missingSource); err != nil {
			return 0, false, err
		}
		if missingSource {
			return 0, false, nil
		}

		args := make([]any, 0, len(chunk)+3)
		for _, k := range chunk {
			args = append(args, k)
		}
		args = append(args, highWater, start, cappedEnd)

		querySQL := fmt.Sprintf(`select u.id, u.timestamp_ms, u.total_tokens, u.failed, coalesce(u.requested_model, '')
			from usage_events u
			join gateway_usage_identity_projection_v1 p on p.usage_event_id = u.id
			where p.api_key_state = 'mapped' and p.api_key_id in (%s)
			and u.id <= ? and u.timestamp_ms >= ? and u.timestamp_ms < ?`, inClause)
		rows, err := tx.QueryContext(ctx, querySQL, args...)
		if err != nil {
			return 0, false, err
		}
		for rows.Next() {
			var eventID, tsMS, tokens, failed int64
			var rawModel string
			if err := rows.Scan(&eventID, &tsMS, &tokens, &failed, &rawModel); err != nil {
				_ = rows.Close()
				return 0, false, err
			}
			if !recordEvent(eventID, tsMS, tokens, failed, rawModel) {
				_ = rows.Close()
				return 0, false, nil
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return 0, false, err
		}
		_ = rows.Close()
	}

	for _, b := range norm.bounded {
		var missingSource bool
		if err := tx.QueryRowContext(ctx, `select exists (
			select 1 from gateway_usage_identity_projection_v1 p
			left join usage_events u on u.id = p.usage_event_id
			where p.api_key_state = 'mapped' and p.api_key_id = ?
			and p.usage_event_id <= ? and p.evidence_timestamp_ms >= ?
			and p.evidence_timestamp_ms < ? and u.id is null
		)`, b.apiKeyID, highWater, b.bounds.startMS, b.bounds.endMS).Scan(&missingSource); err != nil {
			return 0, false, err
		}
		if missingSource {
			return 0, false, nil
		}

		rows, err := tx.QueryContext(ctx, `select u.id, u.timestamp_ms, u.total_tokens, u.failed, coalesce(u.requested_model, '')
			from usage_events u
			join gateway_usage_identity_projection_v1 p on p.usage_event_id = u.id
			where p.api_key_state = 'mapped' and p.api_key_id = ?
			and u.id <= ? and u.timestamp_ms >= ? and u.timestamp_ms < ?`,
			b.apiKeyID, highWater, b.bounds.startMS, b.bounds.endMS)
		if err != nil {
			return 0, false, err
		}
		for rows.Next() {
			var eventID, tsMS, tokens, failed int64
			var rawModel string
			if err := rows.Scan(&eventID, &tsMS, &tokens, &failed, &rawModel); err != nil {
				_ = rows.Close()
				return 0, false, err
			}
			if !recordEvent(eventID, tsMS, tokens, failed, rawModel) {
				_ = rows.Close()
				return 0, false, nil
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return 0, false, err
		}
		_ = rows.Close()
	}

	ownership, hashes, err := loadSecretHashOwnershipTx(ctx, tx, norm.allKeys)
	if err != nil {
		return 0, false, err
	}
	for offset := 0; offset < len(hashes); offset += keyChunkSize {
		end := min(offset+keyChunkSize, len(hashes))
		chunk := hashes[offset:end]
		inClause := placeholders(len(chunk))
		args := make([]any, 0, len(chunk)+5)
		for _, h := range chunk {
			args = append(args, h)
		}
		args = append(args, highWater, start, cappedEnd, start, cappedEnd)

		querySQL := fmt.Sprintf(`select p.usage_event_id, p.api_key_state, p.api_key_source_hash, p.evidence_timestamp_ms,
			u.id, coalesce(u.timestamp_ms, 0), coalesce(u.total_tokens, 0), coalesce(u.failed, 0), coalesce(u.requested_model, '')
			from gateway_usage_identity_projection_v1 p
			left join usage_events u on u.id = p.usage_event_id
			where p.api_key_state in ('stale', 'ambiguous')
			and p.api_key_source_hash in (%s)
			and p.usage_event_id <= ?
			and (
				(u.id is null and p.evidence_timestamp_ms >= ? and p.evidence_timestamp_ms < ?)
				or (u.id is not null and u.timestamp_ms >= ? and u.timestamp_ms < ?)
			)`, inClause)
		rows, err := tx.QueryContext(ctx, querySQL, args...)
		if err != nil {
			return 0, false, err
		}
		for rows.Next() {
			var eventID int64
			var state, sourceHash string
			var evidenceTS int64
			var usageID sql.NullInt64
			var usageTS, tokens, failed int64
			var rawModel string
			if err := rows.Scan(&eventID, &state, &sourceHash, &evidenceTS, &usageID, &usageTS, &tokens, &failed, &rawModel); err != nil {
				_ = rows.Close()
				return 0, false, err
			}
			own := ownership[sourceHash]
			if own == nil {
				continue
			}
			evTS := evidenceTS
			if usageID.Valid {
				evTS = usageTS
			}
			if !norm.anyOwnerMatchesTS(own.owners, evTS) {
				continue
			}
			if state == "stale" && own.soleOwner != "" && own.minRetiredAtMS > 0 && evTS >= own.minRetiredAtMS {
				if !usageID.Valid || !recordEvent(eventID, usageTS, tokens, failed, rawModel) {
					_ = rows.Close()
					return 0, false, nil
				}
			} else {
				_ = rows.Close()
				return 0, false, nil
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return 0, false, err
		}
		_ = rows.Close()
	}

	slices.SortFunc(events, func(a, b rollingUsageEvent) int {
		if c := cmp.Compare(a.timestampMS, b.timestampMS); c != 0 {
			return c
		}
		return cmp.Compare(a.id, b.id)
	})

	var totalUsed int64
	for _, ev := range events {
		if ev.value > math.MaxInt64-totalUsed {
			return 0, false, nil
		}
		totalUsed += ev.value
	}
	if totalUsed < limitValue {
		return 0, false, nil
	}

	remaining := totalUsed
	for i := 0; i < len(events); {
		ts := events[i].timestampMS
		var bucketSum int64
		for i < len(events) && events[i].timestampMS == ts {
			bucketSum += events[i].value
			i++
		}
		remaining -= bucketSum
		if remaining < limitValue {
			if ts > math.MaxInt64-durationMS {
				return 0, false, nil
			}
			return ts + durationMS, true, nil
		}
	}
	return 0, false, nil
}

// EarliestUsageResult describes the outcome of scanning earliest committed
// usage evidence across one or more keys up to highWater.
type EarliestUsageResult struct {
	TimestampMS                  int64
	Found                        bool
	ModelIncomplete              bool
	SourceIncomplete             bool
	HasIdentityIncomplete        bool
	EarliestIdentityIncompleteTS int64
}

// Incomplete reports whether missing requested_model, missing raw usage_events,
// or incomplete identity evidence prevented proving whether an earlier matching
// event existed.
func (r EarliestUsageResult) Incomplete() bool {
	return r.ModelIncomplete || r.SourceIncomplete || r.HasIdentityIncomplete
}

// EarliestUsageTimestampTx finds the earliest committed usage timestamp across
// apiKeyIDs (optionally filtered to modelSelector and bounded by highWater > 0)
// to derive/seed persistent first_use anchors when not yet cached.
func EarliestUsageTimestampTx(ctx context.Context, tx *sql.Tx, apiKeyIDs []identity.APIKeyID, modelSelector string, highWater int64) (EarliestUsageResult, error) {
	return EarliestUsageTimestampForScopesTx(ctx, tx, apiKeyIDsToScopes(apiKeyIDs), modelSelector, highWater)
}

// EarliestUsageTimestampInWindowTx finds the earliest committed usage timestamp
// inside [start, cappedEnd) across apiKeyIDs, matching modelSelector when set.
func EarliestUsageTimestampInWindowTx(ctx context.Context, tx *sql.Tx, apiKeyIDs []identity.APIKeyID, modelSelector string, highWater, start, cappedEnd int64) (EarliestUsageResult, error) {
	return EarliestUsageTimestampInWindowForScopesTx(ctx, tx, apiKeyIDsToScopes(apiKeyIDs), modelSelector, highWater, start, cappedEnd)
}

// EarliestUsageTimestampForScopesTx is the interval-aware counterpart to
// EarliestUsageTimestampTx.
func EarliestUsageTimestampForScopesTx(ctx context.Context, tx *sql.Tx, memberScopes []MemberScope, modelSelector string, highWater int64) (EarliestUsageResult, error) {
	return earliestUsageTimestampForScopesTx(ctx, tx, memberScopes, modelSelector, highWater, false, 0, 0, true)
}

// EarliestUsageTimestampInWindowForScopesTx is the interval-aware counterpart
// to EarliestUsageTimestampInWindowTx.
func EarliestUsageTimestampInWindowForScopesTx(ctx context.Context, tx *sql.Tx, memberScopes []MemberScope, modelSelector string, highWater, start, cappedEnd int64) (EarliestUsageResult, error) {
	return earliestUsageTimestampForScopesTx(ctx, tx, memberScopes, modelSelector, highWater, true, start, cappedEnd, true)
}

func earliestUsageTimestampForScopesTx(ctx context.Context, tx *sql.Tx, memberScopes []MemberScope, modelSelector string, highWater int64, hasBounds bool, start, cappedEnd int64, includeStale bool) (EarliestUsageResult, error) {
	if highWater <= 0 {
		return EarliestUsageResult{}, nil
	}
	norm := normalizeMemberScopes(memberScopes, hasBounds, start, cappedEnd)
	if norm.empty() {
		return EarliestUsageResult{}, nil
	}

	var best int64
	found := false
	var hasModelIncomplete bool
	var earliestModelIncompleteTS int64
	var hasOrphan bool
	var earliestOrphanTS int64
	var hasIdentityIncomplete bool
	var earliestIdentityIncompleteTS int64

	recordBest := func(ts int64) {
		if ts > 0 && (!found || ts < best) {
			best = ts
			found = true
		}
	}
	recordModelIncomplete := func(ts int64) {
		if !hasModelIncomplete || ts < earliestModelIncompleteTS {
			hasModelIncomplete = true
			earliestModelIncompleteTS = ts
		}
	}
	recordOrphan := func(ts int64) {
		if !hasOrphan || ts < earliestOrphanTS {
			hasOrphan = true
			earliestOrphanTS = ts
		}
	}
	recordIdentityIncomplete := func(ts int64) {
		if !hasIdentityIncomplete || ts < earliestIdentityIncompleteTS {
			hasIdentityIncomplete = true
			earliestIdentityIncompleteTS = ts
		}
	}

	gapCache := legacyGapCacheFromContext(ctx)
	if gapCache == nil {
		gapCache = &legacyGapVerifyCache{}
	}

	// 1. Unbounded keys (chunked).
	for offset := 0; offset < len(norm.unboundedKeys); offset += keyChunkSize {
		end := min(offset+keyChunkSize, len(norm.unboundedKeys))
		chunk := norm.unboundedKeys[offset:end]
		inClause := placeholders(len(chunk))

		orphanArgs := make([]any, 0, len(chunk)+3)
		for _, k := range chunk {
			orphanArgs = append(orphanArgs, k)
		}
		orphanFilters := " and p.usage_event_id <= ?"
		orphanArgs = append(orphanArgs, highWater)
		if hasBounds {
			orphanFilters += " and p.evidence_timestamp_ms >= ? and p.evidence_timestamp_ms < ?"
			orphanArgs = append(orphanArgs, start, cappedEnd)
		}
		var orphanCount int64
		var orphanMinTS int64
		orphanSQL := fmt.Sprintf(`select count(*), coalesce(min(p.evidence_timestamp_ms), 0)
			from gateway_usage_identity_projection_v1 p
			left join usage_events u on u.id = p.usage_event_id
			where p.api_key_state = 'mapped' and p.api_key_id in (%s)%s
			and u.id is null`, inClause, orphanFilters)
		if err := tx.QueryRowContext(ctx, orphanSQL, orphanArgs...).Scan(&orphanCount, &orphanMinTS); err != nil {
			return EarliestUsageResult{}, err
		}
		if orphanCount > 0 {
			recordOrphan(orphanMinTS)
		}
		if err := verifyArchiveAndLegacyGapForKeysTx(ctx, tx, gapCache, chunk, highWater, hasBounds, start, hasBounds, cappedEnd); err != nil {
			if errors.Is(err, ErrSourceIncomplete) {
				recordOrphan(0)
			} else {
				return EarliestUsageResult{}, err
			}
		}

		args := make([]any, 0, len(chunk)+3)
		for _, k := range chunk {
			args = append(args, k)
		}
		filters := " and u.id <= ?"
		args = append(args, highWater)
		if hasBounds {
			filters += " and u.timestamp_ms >= ? and u.timestamp_ms < ?"
			args = append(args, start, cappedEnd)
		}

		if modelSelector == "" {
			var earliest sql.NullInt64
			querySQL := fmt.Sprintf(`select min(u.timestamp_ms)
				from usage_events u
				join gateway_usage_identity_projection_v1 p on p.usage_event_id = u.id
				where p.api_key_state = 'mapped' and p.api_key_id in (%s)%s`, inClause, filters)
			if err := tx.QueryRowContext(ctx, querySQL, args...).Scan(&earliest); err != nil {
				return EarliestUsageResult{}, err
			}
			if earliest.Valid {
				recordBest(earliest.Int64)
			}
			continue
		}

		querySQL := fmt.Sprintf(`select u.timestamp_ms, coalesce(u.requested_model, '')
			from usage_events u
			join gateway_usage_identity_projection_v1 p on p.usage_event_id = u.id
			where p.api_key_state = 'mapped' and p.api_key_id in (%s)%s
			order by u.timestamp_ms asc, u.id asc`, inClause, filters)
		rows, err := tx.QueryContext(ctx, querySQL, args...)
		if err != nil {
			return EarliestUsageResult{}, err
		}
		for rows.Next() {
			var tsMS int64
			var rawModel string
			if err := rows.Scan(&tsMS, &rawModel); err != nil {
				_ = rows.Close()
				return EarliestUsageResult{}, err
			}
			if strings.TrimSpace(rawModel) == "" {
				recordModelIncomplete(tsMS)
				break
			}
			canonical, err := resourcepolicy.CanonicalizeRequestedModel(rawModel)
			if err != nil {
				recordModelIncomplete(tsMS)
				break
			}
			if canonical != modelSelector {
				continue
			}
			recordBest(tsMS)
			break
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return EarliestUsageResult{}, err
		}
		_ = rows.Close()
	}

	// 2. Bounded historical membership intervals.
	for _, b := range norm.bounded {
		orphanFilters := " and p.usage_event_id <= ?"
		orphanArgs := []any{b.apiKeyID, highWater}
		if b.bounds.hasStart {
			orphanFilters += " and p.evidence_timestamp_ms >= ?"
			orphanArgs = append(orphanArgs, b.bounds.startMS)
		}
		if b.bounds.hasEnd {
			orphanFilters += " and p.evidence_timestamp_ms < ?"
			orphanArgs = append(orphanArgs, b.bounds.endMS)
		}
		var orphanCount int64
		var orphanMinTS int64
		orphanSQL := `select count(*), coalesce(min(p.evidence_timestamp_ms), 0)
			from gateway_usage_identity_projection_v1 p
			left join usage_events u on u.id = p.usage_event_id
			where p.api_key_state = 'mapped' and p.api_key_id = ?` + orphanFilters + ` and u.id is null`
		if err := tx.QueryRowContext(ctx, orphanSQL, orphanArgs...).Scan(&orphanCount, &orphanMinTS); err != nil {
			return EarliestUsageResult{}, err
		}
		if orphanCount > 0 {
			recordOrphan(orphanMinTS)
		}
		if err := verifyArchiveAndLegacyGapForKeysTx(ctx, tx, gapCache, []identity.APIKeyID{b.apiKeyID}, highWater, b.bounds.hasStart, b.bounds.startMS, b.bounds.hasEnd, b.bounds.endMS); err != nil {
			if errors.Is(err, ErrSourceIncomplete) {
				recordOrphan(0)
			} else {
				return EarliestUsageResult{}, err
			}
		}

		filters := " and u.id <= ?"
		args := []any{b.apiKeyID, highWater}
		if b.bounds.hasStart {
			filters += " and u.timestamp_ms >= ?"
			args = append(args, b.bounds.startMS)
		}
		if b.bounds.hasEnd {
			filters += " and u.timestamp_ms < ?"
			args = append(args, b.bounds.endMS)
		}

		if modelSelector == "" {
			var earliest sql.NullInt64
			querySQL := `select min(u.timestamp_ms)
				from usage_events u
				join gateway_usage_identity_projection_v1 p on p.usage_event_id = u.id
				where p.api_key_state = 'mapped' and p.api_key_id = ?` + filters
			if err := tx.QueryRowContext(ctx, querySQL, args...).Scan(&earliest); err != nil {
				return EarliestUsageResult{}, err
			}
			if earliest.Valid {
				recordBest(earliest.Int64)
			}
			continue
		}

		querySQL := `select u.timestamp_ms, coalesce(u.requested_model, '')
			from usage_events u
			join gateway_usage_identity_projection_v1 p on p.usage_event_id = u.id
			where p.api_key_state = 'mapped' and p.api_key_id = ?` + filters + `
			order by u.timestamp_ms asc, u.id asc`
		rows, err := tx.QueryContext(ctx, querySQL, args...)
		if err != nil {
			return EarliestUsageResult{}, err
		}
		for rows.Next() {
			var tsMS int64
			var rawModel string
			if err := rows.Scan(&tsMS, &rawModel); err != nil {
				_ = rows.Close()
				return EarliestUsageResult{}, err
			}
			if strings.TrimSpace(rawModel) == "" {
				recordModelIncomplete(tsMS)
				break
			}
			canonical, err := resourcepolicy.CanonicalizeRequestedModel(rawModel)
			if err != nil {
				recordModelIncomplete(tsMS)
				break
			}
			if canonical != modelSelector {
				continue
			}
			recordBest(tsMS)
			break
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return EarliestUsageResult{}, err
		}
		_ = rows.Close()
	}

	if includeStale {
		// 3. Stale/ambiguous identity evidence on hashes associated with evaluated keys.
		ownership, hashes, err := loadSecretHashOwnershipTx(ctx, tx, norm.allKeys)
		if err != nil {
			return EarliestUsageResult{}, err
		}
		for offset := 0; offset < len(hashes); offset += keyChunkSize {
			end := min(offset+keyChunkSize, len(hashes))
			chunk := hashes[offset:end]
			inClause := placeholders(len(chunk))
			args := make([]any, 0, len(chunk)+5)
			for _, h := range chunk {
				args = append(args, h)
			}
			args = append(args, highWater)
			boundFilter := ""
			if hasBounds {
				boundFilter = ` and (
				(u.id is null and p.evidence_timestamp_ms >= ? and p.evidence_timestamp_ms < ?)
				or (u.id is not null and u.timestamp_ms >= ? and u.timestamp_ms < ?)
			)`
				args = append(args, start, cappedEnd, start, cappedEnd)
			}

			querySQL := fmt.Sprintf(`select p.api_key_state, p.api_key_source_hash, p.evidence_timestamp_ms,
			u.id, coalesce(u.timestamp_ms, 0), coalesce(u.requested_model, '')
			from gateway_usage_identity_projection_v1 p
			left join usage_events u on u.id = p.usage_event_id
			where p.api_key_state in ('stale', 'ambiguous')
			and p.api_key_source_hash in (%s)
			and p.usage_event_id <= ?%s
			order by coalesce(u.timestamp_ms, p.evidence_timestamp_ms) asc, p.usage_event_id asc`, inClause, boundFilter)
			rows, err := tx.QueryContext(ctx, querySQL, args...)
			if err != nil {
				return EarliestUsageResult{}, err
			}
			for rows.Next() {
				var state, sourceHash string
				var evidenceTS int64
				var usageID sql.NullInt64
				var usageTS int64
				var rawModel string
				if err := rows.Scan(&state, &sourceHash, &evidenceTS, &usageID, &usageTS, &rawModel); err != nil {
					_ = rows.Close()
					return EarliestUsageResult{}, err
				}
				own := ownership[sourceHash]
				if own == nil {
					continue
				}
				evTS := evidenceTS
				if usageID.Valid {
					evTS = usageTS
				}
				if !norm.anyOwnerMatchesTS(own.owners, evTS) {
					continue
				}
				if state == "stale" && own.soleOwner != "" && own.minRetiredAtMS > 0 && evTS >= own.minRetiredAtMS {
					if !usageID.Valid {
						recordOrphan(evidenceTS)
						continue
					}
					if modelSelector != "" {
						if strings.TrimSpace(rawModel) == "" {
							recordModelIncomplete(usageTS)
							continue
						}
						canonical, err := resourcepolicy.CanonicalizeRequestedModel(rawModel)
						if err != nil {
							recordModelIncomplete(usageTS)
							continue
						}
						if canonical != modelSelector {
							continue
						}
					}
					recordBest(usageTS)
				} else {
					recordIdentityIncomplete(evTS)
				}
			}
			if err := rows.Err(); err != nil {
				_ = rows.Close()
				return EarliestUsageResult{}, err
			}
			_ = rows.Close()
		}
	}

	modelIncomplete := hasModelIncomplete && (!found || earliestModelIncompleteTS < best)
	sourceIncomplete := hasOrphan && (!found || earliestOrphanTS < best)
	identityIncomplete := hasIdentityIncomplete && (!found || earliestIdentityIncompleteTS < best)
	if modelIncomplete || sourceIncomplete || identityIncomplete {
		res := EarliestUsageResult{
			ModelIncomplete:       modelIncomplete,
			SourceIncomplete:      sourceIncomplete,
			HasIdentityIncomplete: identityIncomplete,
		}
		if identityIncomplete {
			res.EarliestIdentityIncompleteTS = earliestIdentityIncompleteTS
		}
		return res, nil
	}
	return EarliestUsageResult{
		TimestampMS: best,
		Found:       found,
	}, nil
}
