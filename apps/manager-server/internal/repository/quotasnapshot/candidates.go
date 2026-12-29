package quotasnapshot

import (
	"context"
	"strings"
)

// CandidateIndexName identifies the managed index used for bounded quota
// candidate reads. Empty databases prepare it on startup; populated databases
// activate it through offline cleanup-derived. Its definition intentionally
// matches v2 so in-place/whole-DB upgrades from 1.14 reuse the index without
// schema collision or rebuild (v2 deferred copy-in prepares indexes separately).
const CandidateIndexName = "idx_quota_snapshots_candidates"

const (
	candidateWindowKeyExpr = `coalesce(cast(logical_window_id as text), 'legacy:' || provider_window_id || char(0) || model_scope_kind || char(0) || coalesce(model_scope_key, '') || char(0) || coalesce(model_ids_json, ''))`

	candidateClaudeClassExpr = `case when provider = 'claude' and model_scope_kind = 'all' and provider_window_id in ('five-hour', 'seven-day') then 2 * (cycle_end_ms is not null) + (used_percent is not null or remaining_percent is not null or used_value is not null or limit_value is not null) else 0 end`

	candidatePartialPredicate = `(observation_id is null or logical_window_id is not null)`
)

// CandidateIndexSQL defines the partial expression index supporting partition
// discovery and per-partition reverse-time seeks for ListCandidates.
const CandidateIndexSQL = `create index if not exists ` + CandidateIndexName + ` on account_quota_snapshots(
	account_key,
	provider,
	` + candidateWindowKeyExpr + `,
	source,
	` + candidateClaudeClassExpr + `,
	observed_at_ms desc,
	id desc,
	observation_id
) where ` + candidatePartialPredicate

func candidateWindowKeyExprFor(alias string) string {
	prefix := ""
	if alias != "" {
		prefix = alias + "."
	}
	return `coalesce(cast(` + prefix + `logical_window_id as text), 'legacy:' || ` + prefix + `provider_window_id || char(0) || ` + prefix + `model_scope_kind || char(0) || coalesce(` + prefix + `model_scope_key, '') || char(0) || coalesce(` + prefix + `model_ids_json, ''))`
}

func candidateClaudeClassExprFor(alias string) string {
	prefix := ""
	if alias != "" {
		prefix = alias + "."
	}
	return `case when ` + prefix + `provider = 'claude' and ` + prefix + `model_scope_kind = 'all' and ` + prefix + `provider_window_id in ('five-hour', 'seven-day') then 2 * (` + prefix + `cycle_end_ms is not null) + (` + prefix + `used_percent is not null or ` + prefix + `remaining_percent is not null or ` + prefix + `used_value is not null or ` + prefix + `limit_value is not null) else 0 end`
}

const candidateHydrationColumns = `
		s.id, coalesce(s.observation_id, 0), coalesce(s.logical_window_id, 0),
		coalesce(s.activation_id, 0), coalesce(s.cycle_id, 0),
		s.account_key, s.provider, s.provider_window_id, s.window_kind, s.window_mode,
		s.model_scope_kind, coalesce(s.model_scope_key, ''), coalesce(s.model_ids_json, ''),
		coalesce(s.scope_fingerprint, ''), coalesce(s.content_hash, ''),
		s.source, coalesce(s.source_observation_id, ''), s.observed_at_ms,
		s.boundary_accuracy, s.cycle_start_ms, s.cycle_end_ms, s.duration_seconds,
		s.used_percent, s.remaining_percent, s.used_value, s.limit_value,
		coalesce(s.quota_unit, ''), s.reset_credits_available,
		coalesce(s.reset_credits_json, ''), coalesce(s.plan_type, ''), s.created_at_ms`

const candidateAvailabilityOrderExpr = `case when s.observation_id is null then 0 else case coalesce(window.availability, 'inactive') when 'active' then 0 when 'pending_absent' then 1 else 2 end end`

func (r *repository) hasCandidateIndex(ctx context.Context) (bool, error) {
	r.candidateIndexMu.RLock()
	ready := r.candidateIndexReady
	r.candidateIndexMu.RUnlock()
	if ready {
		return true, nil
	}
	if r.db == nil {
		return false, nil
	}
	var indexed bool
	if err := r.db.QueryRowContext(ctx, `select exists(
		select 1 from sqlite_master
		where type = 'index' and name = ? and tbl_name = 'account_quota_snapshots'
	)`, CandidateIndexName).Scan(&indexed); err != nil {
		return false, err
	}
	if indexed {
		r.candidateIndexMu.Lock()
		r.candidateIndexReady = true
		r.candidateIndexMu.Unlock()
	}
	return indexed, nil
}

// The shared index separates Claude evidence classes for v2. In 1.14 the
// per-class top eight are only a superset: re-rank those IDs by window/source
// so the backport does not change which evidence this version displays.
func buildIndexedCandidatesQuery(accountKey, provider string, limit int) (string, []any) {
	// Enumerate the limited IDs before looking up their rows. A join using
	// candidate.id IN (correlated subquery) can scan candidate after ANALYZE,
	// even if the subquery itself does an indexed seek.

	query := `with recursive partition_heads(id) as (
	select id from (
		select id from account_quota_snapshots
		where account_key = ?1 and provider = ?2
			and ` + candidatePartialPredicate + `
			and ` + excludeLegacyCodexWorkspaceSnapshotSQL("") + `
		order by ` + candidateWindowKeyExpr + `, source, ` + candidateClaudeClassExpr + `
		limit 1
	)
	union all
	select coalesce(
		(select id from account_quota_snapshots
			where account_key = ?1 and provider = ?2
				and ` + candidatePartialPredicate + `
				and ` + candidateWindowKeyExpr + ` = (select ` + candidateWindowKeyExpr + ` from account_quota_snapshots where id = partition_heads.id)
				and source = (select source from account_quota_snapshots where id = partition_heads.id)
				and ` + candidateClaudeClassExpr + ` > (select ` + candidateClaudeClassExpr + ` from account_quota_snapshots where id = partition_heads.id)
			order by ` + candidateClaudeClassExpr + ` limit 1),
		(select id from account_quota_snapshots
			where account_key = ?1 and provider = ?2
				and ` + candidatePartialPredicate + `
				and ` + candidateWindowKeyExpr + ` = (select ` + candidateWindowKeyExpr + ` from account_quota_snapshots where id = partition_heads.id)
				and source > (select source from account_quota_snapshots where id = partition_heads.id)
			order by source, ` + candidateClaudeClassExpr + ` limit 1),
		(select id from account_quota_snapshots
			where account_key = ?1 and provider = ?2
				and ` + candidatePartialPredicate + `
				and ` + candidateWindowKeyExpr + ` > (select ` + candidateWindowKeyExpr + ` from account_quota_snapshots where id = partition_heads.id)
			order by ` + candidateWindowKeyExpr + `, source, ` + candidateClaudeClassExpr + ` limit 1)
	)
	from partition_heads where id is not null
), class_ids as materialized (
	select candidate.id, candidate.observed_at_ms, head.source,
		` + candidateWindowKeyExprFor("head") + ` as window_key
	from partition_heads
	cross join account_quota_snapshots head on head.id = partition_heads.id
	cross join json_each((select json_group_array(id) from (
		select id from account_quota_snapshots
		where account_key = ?1 and provider = ?2
			and ` + candidatePartialPredicate + `
			and ` + candidateWindowKeyExpr + ` = ` + candidateWindowKeyExprFor("head") + `
			and source = head.source
			and ` + candidateClaudeClassExpr + ` = ` + candidateClaudeClassExprFor("head") + `
			and (observation_id is null or exists (
				select 1 from account_quota_observations observation
				where observation.id = account_quota_snapshots.observation_id
					and observation.lifecycle_applied = 1
			))
		order by observed_at_ms desc, id desc
		limit ?3
	))) as picked
	cross join account_quota_snapshots candidate on candidate.id = picked.value
), ranked as (
	select id, row_number() over (
		partition by window_key, source order by observed_at_ms desc, id desc
	) as source_rank from class_ids
)
select` + candidateHydrationColumns + `
from ranked b
cross join account_quota_snapshots s on s.id = b.id
left join account_quota_windows window on window.id = s.logical_window_id
where b.source_rank <= ?3
order by ` + candidateAvailabilityOrderExpr + `,
	b.source_rank, s.observed_at_ms desc, s.id desc
limit ?4`

	return query, []any{accountKey, provider, candidateRowsPerSource, limit}
}

func buildFallbackCandidatesQuery(accountKey, provider string, limit int) (string, []any) {
	where := []string{
		`s.account_key = ?`,
		`s.provider = ?`,
		excludeLegacyCodexWorkspaceSnapshotSQL("s"),
		`(s.observation_id is null or (s.logical_window_id is not null and observation.lifecycle_applied = 1))`,
	}

	query := `with ranked as (
	select
		s.id,
		row_number() over (
			partition by ` + candidateWindowKeyExprFor("s") + `, s.source
			order by s.observed_at_ms desc, s.id desc
		) as source_rank
	from account_quota_snapshots s
	left join account_quota_observations observation on observation.id = s.observation_id
	where ` + strings.Join(where, "\n\t\tand ") + `
)
select` + candidateHydrationColumns + `
from ranked r
cross join account_quota_snapshots s on s.id = r.id
left join account_quota_windows window on window.id = s.logical_window_id
where r.source_rank <= ?
order by ` + candidateAvailabilityOrderExpr + `,
	r.source_rank, s.observed_at_ms desc, s.id desc
limit ?`

	return query, []any{accountKey, provider, candidateRowsPerSource, limit}
}
