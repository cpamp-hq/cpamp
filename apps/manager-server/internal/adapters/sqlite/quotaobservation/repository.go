package quotaobservation

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/adapters/sqlite/policystore"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/ports/identityprojection"
	ports "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/ports/quotaobservation"
)

var ErrSourceNotFound = errors.New("source usage event not found")
var ErrSourceIncomplete = ports.ErrSourceIncomplete
var ErrModelEvidenceIncomplete = ports.ErrModelEvidenceIncomplete

type repository struct{ db *sql.DB }
type view struct{ tx *sql.Tx }

func New(db *sql.DB) ports.Repository { return &repository{db: db} }

func (r *repository) WithSnapshot(ctx context.Context, evaluate func(ports.View) error) error {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := evaluate(view{tx}); err != nil {
		return err
	}
	return tx.Commit()
}

func (v view) Source(ctx context.Context, id int64) (ports.Source, error) {
	var source ports.Source
	err := v.tx.QueryRowContext(ctx, `select id, event_hash, timestamp_ms, coalesce(requested_model, '') from usage_events where id = ?`, id).
		Scan(&source.ID, &source.EventHash, &source.TimestampMS, &source.RequestedModel)
	if errors.Is(err, sql.ErrNoRows) {
		return source, ErrSourceNotFound
	}
	if err != nil {
		return source, err
	}
	if source.ID <= 0 || source.EventHash == "" || source.TimestampMS <= 0 {
		return source, errors.New("invalid source usage event")
	}
	return source, nil
}

func (v view) State(ctx context.Context) (ports.ProjectionState, error) {
	var state ports.ProjectionState
	err := v.tx.QueryRowContext(ctx, `select schema_version, status, last_processed_event_id, binding_revision
		from gateway_usage_identity_projection_state where state_name = 'canonical_identity_v1'`).
		Scan(&state.SchemaVersion, &state.Status, &state.LastProcessedEventID, &state.BindingRevision)
	return state, err
}

func (v view) Projection(ctx context.Context, id int64) (*identityprojection.UsageIdentityProjection, error) {
	var p identityprojection.UsageIdentityProjection
	var keyID, credentialID sql.NullString
	err := v.tx.QueryRowContext(ctx, `select usage_event_id, event_hash, request_id, evidence_timestamp_ms,
		api_key_state, api_key_id, api_key_source_hash, credential_state, credential_id,
		credential_source_auth_id, schema_version, projected_at_ms
		from gateway_usage_identity_projection_v1 where usage_event_id = ?`, id).
		Scan(&p.UsageEventID, &p.EventHash, &p.RequestID, &p.EvidenceTimestampMS,
			&p.APIKeyState, &keyID, &p.APIKeySourceHash, &p.CredentialState, &credentialID,
			&p.CredentialSourceAuthID, &p.SchemaVersion, &p.ProjectedAtMS)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if keyID.Valid {
		p.APIKeyID = &keyID.String
	}
	if credentialID.Valid {
		p.CredentialID = &credentialID.String
	}
	return &p, nil
}

func (v view) Binding(ctx context.Context, id identity.APIKeyID) (*resourcepolicy.PolicyBinding, error) {
	var b resourcepolicy.PolicyBinding
	var revision int64
	err := v.tx.QueryRowContext(ctx, `select api_key_id, policy_id, revision, enabled, created_at_ms, updated_at_ms
		from gateway_api_key_policy_bindings where api_key_id = ?`, id).
		Scan(&b.APIKeyID, &b.PolicyID, &revision, &b.Enabled, &b.CreatedAtMS, &b.UpdatedAtMS)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	b.Revision = resourcepolicy.Revision(revision)
	if err := b.Validate(); err != nil {
		return nil, fmt.Errorf("invalid persisted binding: %w", err)
	}
	return &b, nil
}

func (v view) Policy(ctx context.Context, id resourcepolicy.PolicyID) (resourcepolicy.QuotaPolicy, error) {
	return policystore.LoadPolicyTx(ctx, v.tx, id)
}

func (v view) HasIncompleteCoverageDays(ctx context.Context, windowStartMS, windowEndMS int64) (bool, error) {
	return HasIncompleteCoverageDaysTx(ctx, v.tx, windowStartMS, windowEndMS)
}

func (v view) HasArchiveDeletedCoverage(ctx context.Context, windowStartMS, windowEndMS int64) (bool, error) {
	return HasArchiveDeletedCoverageTx(ctx, v.tx, windowStartMS, windowEndMS)
}

// HasIncompleteCoverageDaysTx reports whether any UTC day recorded in
// usage_coverage_incomplete_days overlaps the half-open window
// [windowStartMS, windowEndMS).
func HasIncompleteCoverageDaysTx(ctx context.Context, tx *sql.Tx, windowStartMS, windowEndMS int64) (bool, error) {
	if windowEndMS <= windowStartMS {
		return false, nil
	}
	startDay := time.UnixMilli(windowStartMS).UTC().Format("2006-01-02")
	endDay := time.UnixMilli(windowEndMS - 1).UTC().Format("2006-01-02")
	var (
		rows *sql.Rows
		err  error
	)
	if len(startDay) == 10 && len(endDay) == 10 {
		rows, err = tx.QueryContext(ctx, `select day from usage_coverage_incomplete_days where day >= ? and day <= ?`, startDay, endDay)
	} else {
		rows, err = tx.QueryContext(ctx, `select day from usage_coverage_incomplete_days`)
	}
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var dayStr string
		if err := rows.Scan(&dayStr); err != nil {
			return false, err
		}
		if t, parseErr := time.ParseInLocation("2006-01-02", dayStr, time.UTC); parseErr == nil {
			dayStartMS := t.UnixMilli()
			dayEndMS := t.Add(24 * time.Hour).UnixMilli()
			if dayStartMS < windowEndMS && dayEndMS > windowStartMS {
				return true, nil
			}
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	return false, nil
}

const observationQuery = `select u.total_tokens, u.failed
	from usage_events u
	join gateway_usage_identity_projection_v1 p on p.usage_event_id = u.id
	where p.api_key_state = 'mapped' and p.api_key_id = ?
	and u.id <= ? and u.timestamp_ms >= ? and u.timestamp_ms < ?`

func (v view) Observe(ctx context.Context, id identity.APIKeyID, metric resourcepolicy.Metric, highWater, start, cappedEnd int64) (ports.Observation, error) {
	return ObserveTx(ctx, v.tx, id, metric, highWater, start, cappedEnd)
}

func (v view) ObserveModel(ctx context.Context, id identity.APIKeyID, metric resourcepolicy.Metric, modelSelector string, highWater, start, cappedEnd int64) (ports.Observation, error) {
	if modelSelector == "" {
		return ObserveTx(ctx, v.tx, id, metric, highWater, start, cappedEnd)
	}
	return observeMemberScopesTx(ctx, v.tx, apiKeyIDsToScopes([]identity.APIKeyID{id}), metric, modelSelector, highWater, start, cappedEnd, false)
}

func (v view) ResolveFirstUseAnchor(ctx context.Context, id identity.APIKeyID, modelSelector string, highWater int64) (int64, bool, error) {
	basis := policystore.FirstUseBasis(modelSelector)
	if anchor, ok, err := policystore.LoadFirstUseAnchorTx(ctx, v.tx, "key", string(id), basis); err != nil {
		return 0, false, err
	} else if ok && anchor > 0 {
		return anchor, true, nil
	}
	res, err := earliestUsageTimestampForScopesTx(ctx, v.tx, apiKeyIDsToScopes([]identity.APIKeyID{id}), modelSelector, highWater, false, 0, 0, false)
	if err != nil {
		return 0, false, err
	}
	if res.SourceIncomplete {
		return 0, false, ErrSourceIncomplete
	}
	if res.ModelIncomplete {
		return 0, false, ErrModelEvidenceIncomplete
	}
	if !res.Found || res.TimestampMS <= 0 {
		return 0, false, nil
	}
	return res.TimestampMS, true, nil
}

// an existing read-only transaction, failing closed with ErrSourceIncomplete if
// projected evidence inside the window lacks its raw usage_events row.
func ObserveTx(ctx context.Context, tx *sql.Tx, id identity.APIKeyID, metric resourcepolicy.Metric, highWater, start, cappedEnd int64) (ports.Observation, error) {
	// Canonical identity survives archive deletion; the raw-only observation
	// must not present a partial historical window as a complete value.
	var missingSource bool
	if err := tx.QueryRowContext(ctx, `select exists (
		select 1 from gateway_usage_identity_projection_v1 p
		left join usage_events u on u.id = p.usage_event_id
		where p.api_key_state = 'mapped' and p.api_key_id = ?
		and p.usage_event_id <= ? and p.evidence_timestamp_ms >= ?
		and p.evidence_timestamp_ms < ? and u.id is null
	)`, id, highWater, start, cappedEnd).Scan(&missingSource); err != nil {
		return ports.Observation{}, err
	}
	if missingSource {
		return ports.Observation{}, ErrSourceIncomplete
	}
	rows, err := tx.QueryContext(ctx, observationQuery, id, highWater, start, cappedEnd)
	if err != nil {
		return ports.Observation{}, err
	}
	defer rows.Close()
	result := ports.Observation{}
	var sum int64
	for rows.Next() {
		var tokens, failed int64
		if err := rows.Scan(&tokens, &failed); err != nil {
			return ports.Observation{}, err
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
		return ports.Observation{}, err
	}
	if !result.Overflow {
		result.TokenSum = &sum
	}
	return result, nil
}

// EarliestEventTimestampTx returns the earliest usage event timestamp in
// [start, cappedEnd) for one canonical API key up to highWater. Used to compute
// the earliest roll-off timestamp for rolling quota windows when coverage is complete.
func EarliestEventTimestampTx(ctx context.Context, tx *sql.Tx, id identity.APIKeyID, highWater, start, cappedEnd int64) (int64, bool, error) {
	var earliest sql.NullInt64
	err := tx.QueryRowContext(ctx, `select min(u.timestamp_ms)
		from usage_events u
		join gateway_usage_identity_projection_v1 p on p.usage_event_id = u.id
		where p.api_key_state = 'mapped' and p.api_key_id = ?
		and u.id <= ? and u.timestamp_ms >= ? and u.timestamp_ms < ?`,
		id, highWater, start, cappedEnd).Scan(&earliest)
	if err != nil {
		return 0, false, err
	}
	if !earliest.Valid {
		return 0, false, nil
	}
	return earliest.Int64, true, nil
}
