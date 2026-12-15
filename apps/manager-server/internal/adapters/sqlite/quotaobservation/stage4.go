package quotaobservation

import (
	"cmp"
	"context"
	"database/sql"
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
	if modelSelector == "" {
		return ObserveTx(ctx, tx, id, metric, highWater, start, cappedEnd)
	}
	return ObservePoolTx(ctx, tx, []identity.APIKeyID{id}, metric, modelSelector, highWater, start, cappedEnd)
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

// ObservePoolTx computes canonical request/token observations across a set of
// API key IDs (deduplicating by usage_events.id) with optional canonical
// modelSelector filtering.
func ObservePoolTx(ctx context.Context, tx *sql.Tx, apiKeyIDs []identity.APIKeyID, metric resourcepolicy.Metric, modelSelector string, highWater, start, cappedEnd int64) (ports.Observation, error) {
	keys := uniqueAPIKeyIDs(apiKeyIDs)
	if len(keys) == 0 {
		var zero int64
		return ports.Observation{TokenSum: &zero}, nil
	}

	result := ports.Observation{}
	var sum int64
	seenEvents := make(map[int64]struct{})
	sourceIncomplete := false

	for offset := 0; offset < len(keys); offset += keyChunkSize {
		end := offset + keyChunkSize
		if end > len(keys) {
			end = len(keys)
		}
		chunk := keys[offset:end]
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
			if _, dup := seenEvents[eventID]; dup {
				continue
			}
			seenEvents[eventID] = struct{}{}

			if modelSelector != "" {
				if strings.TrimSpace(rawModel) == "" {
					result.ModelIncomplete = true
					continue
				}
				canonical, err := resourcepolicy.CanonicalizeRequestedModel(rawModel)
				if err != nil {
					result.ModelIncomplete = true
					continue
				}
				if canonical != modelSelector {
					continue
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
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return ports.Observation{}, err
		}
		_ = rows.Close()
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
	keys := uniqueAPIKeyIDs(apiKeyIDs)
	if len(keys) == 0 || limitValue <= 0 || durationMS <= 0 {
		return 0, false, nil
	}
	seenEvents := make(map[int64]struct{})
	events := make([]rollingUsageEvent, 0, 64)

	for offset := 0; offset < len(keys); offset += keyChunkSize {
		end := offset + keyChunkSize
		if end > len(keys) {
			end = len(keys)
		}
		chunk := keys[offset:end]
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
			if _, dup := seenEvents[eventID]; dup {
				continue
			}
			seenEvents[eventID] = struct{}{}

			if modelSelector != "" {
				if strings.TrimSpace(rawModel) == "" {
					_ = rows.Close()
					return 0, false, nil
				}
				canonical, err := resourcepolicy.CanonicalizeRequestedModel(rawModel)
				if err != nil {
					_ = rows.Close()
					return 0, false, nil
				}
				if canonical != modelSelector {
					continue
				}
			}

			var val int64
			switch metric {
			case resourcepolicy.MetricRequest:
				val = 1
			case resourcepolicy.MetricToken:
				if tokens < 0 || failed == 0 && tokens == 0 || failed != 0 && failed != 1 {
					_ = rows.Close()
					return 0, false, nil
				}
				val = tokens
			default:
				_ = rows.Close()
				return 0, false, nil
			}
			events = append(events, rollingUsageEvent{
				id:          eventID,
				timestampMS: tsMS,
				value:       val,
			})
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
	TimestampMS      int64
	Found            bool
	ModelIncomplete  bool
	SourceIncomplete bool
}

// Incomplete reports whether missing requested_model or missing raw usage_events
// prevented proving whether an earlier matching event existed.
func (r EarliestUsageResult) Incomplete() bool {
	return r.ModelIncomplete || r.SourceIncomplete
}

// EarliestUsageTimestampTx finds the earliest committed usage timestamp across
// apiKeyIDs (optionally filtered to modelSelector and bounded by highWater > 0)
// to derive/seed persistent first_use anchors when not yet cached.
func EarliestUsageTimestampTx(ctx context.Context, tx *sql.Tx, apiKeyIDs []identity.APIKeyID, modelSelector string, highWater int64) (EarliestUsageResult, error) {
	return earliestUsageTimestampTx(ctx, tx, apiKeyIDs, modelSelector, highWater, false, 0, 0)
}

// EarliestUsageTimestampInWindowTx finds the earliest committed usage timestamp
// inside [start, cappedEnd) across apiKeyIDs, matching modelSelector when set.
func EarliestUsageTimestampInWindowTx(ctx context.Context, tx *sql.Tx, apiKeyIDs []identity.APIKeyID, modelSelector string, highWater, start, cappedEnd int64) (EarliestUsageResult, error) {
	return earliestUsageTimestampTx(ctx, tx, apiKeyIDs, modelSelector, highWater, true, start, cappedEnd)
}

func earliestUsageTimestampTx(ctx context.Context, tx *sql.Tx, apiKeyIDs []identity.APIKeyID, modelSelector string, highWater int64, hasBounds bool, start, cappedEnd int64) (EarliestUsageResult, error) {
	keys := uniqueAPIKeyIDs(apiKeyIDs)
	if len(keys) == 0 || highWater <= 0 || (hasBounds && cappedEnd <= start) {
		return EarliestUsageResult{}, nil
	}
	var best int64
	found := false
	var hasModelIncomplete bool
	var earliestModelIncompleteTS int64
	var hasOrphan bool
	var earliestOrphanTS int64

	for offset := 0; offset < len(keys); offset += keyChunkSize {
		end := offset + keyChunkSize
		if end > len(keys) {
			end = len(keys)
		}
		chunk := keys[offset:end]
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
			if !hasOrphan || orphanMinTS < earliestOrphanTS {
				hasOrphan = true
				earliestOrphanTS = orphanMinTS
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
			if earliest.Valid && earliest.Int64 > 0 {
				if !found || earliest.Int64 < best {
					best = earliest.Int64
					found = true
				}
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
				if !hasModelIncomplete || tsMS < earliestModelIncompleteTS {
					hasModelIncomplete = true
					earliestModelIncompleteTS = tsMS
				}
				break
			}
			canonical, err := resourcepolicy.CanonicalizeRequestedModel(rawModel)
			if err != nil {
				if !hasModelIncomplete || tsMS < earliestModelIncompleteTS {
					hasModelIncomplete = true
					earliestModelIncompleteTS = tsMS
				}
				break
			}
			if canonical != modelSelector {
				continue
			}
			if tsMS > 0 && (!found || tsMS < best) {
				best = tsMS
				found = true
			}
			break
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return EarliestUsageResult{}, err
		}
		_ = rows.Close()
	}

	modelIncomplete := hasModelIncomplete && (!found || earliestModelIncompleteTS < best)
	sourceIncomplete := hasOrphan && (!found || earliestOrphanTS < best)
	if modelIncomplete || sourceIncomplete {
		return EarliestUsageResult{
			ModelIncomplete:  modelIncomplete,
			SourceIncomplete: sourceIncomplete,
		}, nil
	}
	return EarliestUsageResult{
		TimestampMS: best,
		Found:       found,
	}, nil
}
