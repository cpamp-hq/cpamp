package freshkeys

import (
	"context"
	"database/sql"
	"errors"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
)

// PolicyRevision returns the current monotonic governance policy revision.
func (r *Repository) PolicyRevision(ctx context.Context) (int64, error) {
	var revision int64
	err := r.db.QueryRowContext(ctx, `select revision from governance_policy_state where id = 1`).Scan(&revision)
	if errors.Is(err, sql.ErrNoRows) {
		return 1, nil
	}
	if err != nil {
		return 0, err
	}
	if revision < 1 {
		return 1, nil
	}
	return revision, nil
}

// RetiredSecretHash is a previously rotated secret digest retained in
// fresh_client_api_key_secret_history so policy snapshots can explicitly mark
// it revoked instead of dropping it to unknown.
type RetiredSecretHash struct {
	KeyID       identity.APIKeyID
	SecretHash  string
	RetiredAtMS int64
}

// BoundPolicyTraffic carries the active policy traffic payload bound to one
// canonical API key, read inside the same read-only snapshot transaction as
// key records and governance revision.
type BoundPolicyTraffic struct {
	PolicyID       string
	PolicyRevision int64
	TrafficJSON    string
}

// BoundPolicyRequestQuotaRule carries one persisted v2 quota rule from
// gateway_quota_policy_rules_v2 for an active bound policy.
type BoundPolicyRequestQuotaRule struct {
	RuleID         string
	Metric         string
	Enforcement    string
	Action         string
	Durability     string
	LimitValue     int64
	WindowKind     string
	DurationMS     *int64
	CalendarMonths *int64
	AnchorAtMS     *int64
	Timezone       string
}

// BoundPolicyRequestQuota carries all persisted v2 quota rules for an active
// policy bound to one canonical API key so snapshot construction validates
// every rule fail-closed before emitting hard request-quota rules.
type BoundPolicyRequestQuota struct {
	PolicyID          string
	PolicyRevision    int64
	PolicyEnforcement string
	PolicyAction      string
	Rules             []BoundPolicyRequestQuotaRule
}

// BoundPolicyModelAccess carries the active policy model_access_json payload
// bound to one canonical API key.
type BoundPolicyModelAccess struct {
	PolicyID        string
	PolicyRevision  int64
	ModelAccessJSON string
}

// PolicyStateSnapshot holds the atomically consistent single-transaction read
// of all governance inputs used to build Manager's PolicySnapshot.
type PolicyStateSnapshot struct {
	Records      []Record
	Retired      []RetiredSecretHash
	Traffic      map[identity.APIKeyID]BoundPolicyTraffic
	RequestQuota map[identity.APIKeyID]BoundPolicyRequestQuota
	ModelAccess  map[identity.APIKeyID]BoundPolicyModelAccess
	Revision     int64
	RestoreEpoch uint64
}

// ListWithPolicyRevision reads the governance policy revision and all staged
// client keys in a single read-only database transaction so callers observe an
// atomically consistent snapshot.
func (r *Repository) ListWithPolicyRevision(ctx context.Context) ([]Record, int64, error) {
	records, _, revision, err := r.ListPolicyState(ctx, 0)
	if err != nil {
		return nil, 0, err
	}
	return records, revision, nil
}

// ListPolicyState reads the governance policy revision, all staged client keys,
// and up to retiredLimit newest retired secret hashes from rotation history in
// a single read-only database transaction so callers observe an atomically
// consistent snapshot. When retiredLimit <= 0, retired secret history is not queried.
func (r *Repository) ListPolicyState(ctx context.Context, retiredLimit int) ([]Record, []RetiredSecretHash, int64, error) {
	snap, err := r.ListPolicyStateSnapshot(ctx, retiredLimit)
	if err != nil {
		return nil, nil, 0, err
	}
	return snap.Records, snap.Retired, snap.Revision, nil
}

// ListPolicyStateWithTraffic reads the governance policy revision, all staged
// client keys, bounded retired secret history, and active bound policy traffic
// configs (binding enabled=1 and policy state='active') in one read-only
// database transaction.
func (r *Repository) ListPolicyStateWithTraffic(ctx context.Context, retiredLimit int) ([]Record, []RetiredSecretHash, map[identity.APIKeyID]BoundPolicyTraffic, int64, error) {
	snap, err := r.ListPolicyStateSnapshot(ctx, retiredLimit)
	if err != nil {
		return nil, nil, nil, 0, err
	}
	return snap.Records, snap.Retired, snap.Traffic, snap.Revision, nil
}

// ListPolicyStateSnapshot reads the governance policy revision, restore epoch,
// all staged client keys, bounded retired secret history, and active bound
// traffic, hard request-quota, and model-access policies in one read-only
// SQLite transaction.
func (r *Repository) ListPolicyStateSnapshot(ctx context.Context, retiredLimit int) (PolicyStateSnapshot, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return PolicyStateSnapshot{}, err
	}
	defer tx.Rollback()

	var revision int64
	var restoreEpoch int64
	err = tx.QueryRowContext(ctx, `select revision, restore_epoch from governance_policy_state where id = 1`).Scan(&revision, &restoreEpoch)
	if errors.Is(err, sql.ErrNoRows) {
		revision = 1
		restoreEpoch = 1
	} else if err != nil {
		return PolicyStateSnapshot{}, err
	} else {
		if revision < 1 {
			revision = 1
		}
		if restoreEpoch < 1 {
			restoreEpoch = 1
		}
	}

	records, err := listRecords(ctx, tx)
	if err != nil {
		return PolicyStateSnapshot{}, err
	}
	retired, err := listRetiredSecretHashes(ctx, tx, retiredLimit)
	if err != nil {
		return PolicyStateSnapshot{}, err
	}
	boundTraffic, boundModelAccess, err := listActiveBoundPolicyConfigs(ctx, tx)
	if err != nil {
		return PolicyStateSnapshot{}, err
	}
	boundRequestQuota, err := listActiveBoundQuotaRules(ctx, tx)
	if err != nil {
		return PolicyStateSnapshot{}, err
	}
	return PolicyStateSnapshot{
		Records:      records,
		Retired:      retired,
		Traffic:      boundTraffic,
		RequestQuota: boundRequestQuota,
		ModelAccess:  boundModelAccess,
		Revision:     revision,
		RestoreEpoch: uint64(restoreEpoch),
	}, nil
}

func listActiveBoundPolicyConfigs(ctx context.Context, q queryer) (map[identity.APIKeyID]BoundPolicyTraffic, map[identity.APIKeyID]BoundPolicyModelAccess, error) {
	rows, err := q.QueryContext(ctx, `select b.api_key_id, p.id, p.revision, p.traffic_json, p.model_access_json
		from gateway_api_key_policy_bindings b
		join gateway_quota_policies p on p.id = b.policy_id
		where b.enabled = 1 and p.state = 'active' and (p.traffic_json <> '' or p.model_access_json <> '')`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	traffic := make(map[identity.APIKeyID]BoundPolicyTraffic)
	modelAccess := make(map[identity.APIKeyID]BoundPolicyModelAccess)
	for rows.Next() {
		var keyID identity.APIKeyID
		var policyID string
		var policyRev int64
		var trafficJSON string
		var modelAccessJSON string
		if err := rows.Scan(&keyID, &policyID, &policyRev, &trafficJSON, &modelAccessJSON); err != nil {
			return nil, nil, err
		}
		if trafficJSON != "" {
			traffic[keyID] = BoundPolicyTraffic{
				PolicyID:       policyID,
				PolicyRevision: policyRev,
				TrafficJSON:    trafficJSON,
			}
		}
		if modelAccessJSON != "" {
			modelAccess[keyID] = BoundPolicyModelAccess{
				PolicyID:        policyID,
				PolicyRevision:  policyRev,
				ModelAccessJSON: modelAccessJSON,
			}
		}
	}
	return traffic, modelAccess, rows.Err()
}

func listActiveBoundQuotaRules(ctx context.Context, q queryer) (map[identity.APIKeyID]BoundPolicyRequestQuota, error) {
	rows, err := q.QueryContext(ctx, `select b.api_key_id, p.id, p.revision, p.enforcement, p.action,
		r.rule_id, r.metric, r.enforcement, r.action, r.durability, r.limit_value,
		r.window_kind, r.duration_ms, r.calendar_months, r.anchor_at_ms, r.timezone
		from gateway_api_key_policy_bindings b
		join gateway_quota_policies p on p.id = b.policy_id
		join gateway_quota_policy_rules_v2 r on r.policy_id = p.id
		where b.enabled = 1 and p.state = 'active'
		order by b.api_key_id asc, r.position asc, r.rule_id asc`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[identity.APIKeyID]BoundPolicyRequestQuota)
	for rows.Next() {
		var keyID identity.APIKeyID
		var policyID string
		var policyRev int64
		var policyEnforcement string
		var policyAction string
		var rule BoundPolicyRequestQuotaRule
		var duration, months, anchor sql.NullInt64
		if err := rows.Scan(&keyID, &policyID, &policyRev, &policyEnforcement, &policyAction,
			&rule.RuleID, &rule.Metric, &rule.Enforcement, &rule.Action, &rule.Durability, &rule.LimitValue,
			&rule.WindowKind, &duration, &months, &anchor, &rule.Timezone); err != nil {
			return nil, err
		}
		if duration.Valid {
			v := duration.Int64
			rule.DurationMS = &v
		}
		if months.Valid {
			v := months.Int64
			rule.CalendarMonths = &v
		}
		if anchor.Valid {
			v := anchor.Int64
			rule.AnchorAtMS = &v
		}
		entry := result[keyID]
		if entry.PolicyID == "" {
			entry.PolicyID = policyID
			entry.PolicyRevision = policyRev
			entry.PolicyEnforcement = policyEnforcement
			entry.PolicyAction = policyAction
		}
		entry.Rules = append(entry.Rules, rule)
		result[keyID] = entry
	}
	return result, rows.Err()
}
func listRetiredSecretHashes(ctx context.Context, q queryer, limit int) ([]RetiredSecretHash, error) {
	if limit <= 0 {
		return []RetiredSecretHash{}, nil
	}
	rows, err := q.QueryContext(ctx, `select api_key_id, secret_hash, retired_at_ms
		from fresh_client_api_key_secret_history
		order by retired_at_ms desc, secret_hash asc, api_key_id asc
		limit ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []RetiredSecretHash{}
	for rows.Next() {
		var entry RetiredSecretHash
		if err := rows.Scan(&entry.KeyID, &entry.SecretHash, &entry.RetiredAtMS); err != nil {
			return nil, err
		}
		if entry.SecretHash != "" {
			result = append(result, entry)
		}
	}
	return result, rows.Err()
}

// SetPaused updates a non-retired key's paused flag and increments the
// monotonic governance policy revision in the same transaction.
func (r *Repository) SetPaused(ctx context.Context, id identity.APIKeyID, paused bool, nowMS int64) (Record, int64, error) {
	if id.Validate() != nil || nowMS < 0 {
		return Record{}, 0, errors.New("invalid pause request")
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return Record{}, 0, err
	}
	defer tx.Rollback()

	current, err := byID(ctx, tx, id)
	if err != nil {
		return Record{}, 0, err
	}
	if current == nil {
		return Record{}, 0, ErrNotFound
	}
	if current.Identity.Lifecycle == identity.LifecycleSuperseded {
		return Record{}, 0, ErrRetired
	}

	pausedInt := 0
	if paused {
		pausedInt = 1
	}
	if _, err := tx.ExecContext(ctx, `update fresh_client_api_keys set paused = ? where api_key_id = ?`, pausedInt, string(id)); err != nil {
		return Record{}, 0, err
	}
	revision, err := bumpPolicyRevisionTx(ctx, tx, nowMS)
	if err != nil {
		return Record{}, 0, err
	}
	updated, err := byID(ctx, tx, id)
	if err != nil {
		return Record{}, 0, err
	}
	if updated == nil {
		return Record{}, 0, ErrNotFound
	}
	if err := tx.Commit(); err != nil {
		return Record{}, 0, err
	}
	return *updated, revision, nil
}

// SetExpiry updates a non-retired key's expires_at_ms (0 clears expiry) and
// increments the monotonic governance policy revision in the same transaction.
func (r *Repository) SetExpiry(ctx context.Context, id identity.APIKeyID, expiresAtMS int64, nowMS int64) (Record, int64, error) {
	if id.Validate() != nil || expiresAtMS < 0 || nowMS < 0 {
		return Record{}, 0, errors.New("invalid expiry request")
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return Record{}, 0, err
	}
	defer tx.Rollback()

	current, err := byID(ctx, tx, id)
	if err != nil {
		return Record{}, 0, err
	}
	if current == nil {
		return Record{}, 0, ErrNotFound
	}
	if current.Identity.Lifecycle == identity.LifecycleSuperseded {
		return Record{}, 0, ErrRetired
	}

	if _, err := tx.ExecContext(ctx, `update fresh_client_api_keys set expires_at_ms = ? where api_key_id = ?`, expiresAtMS, string(id)); err != nil {
		return Record{}, 0, err
	}
	revision, err := bumpPolicyRevisionTx(ctx, tx, nowMS)
	if err != nil {
		return Record{}, 0, err
	}
	updated, err := byID(ctx, tx, id)
	if err != nil {
		return Record{}, 0, err
	}
	if updated == nil {
		return Record{}, 0, ErrNotFound
	}
	if err := tx.Commit(); err != nil {
		return Record{}, 0, err
	}
	return *updated, revision, nil
}

func bumpPolicyRevisionTx(ctx context.Context, tx *sql.Tx, nowMS int64) (int64, error) {
	if nowMS < 0 {
		nowMS = 0
	}
	if _, err := tx.ExecContext(ctx, `insert or ignore into governance_policy_state(id, revision, updated_at_ms) values(1, 1, ?)`, nowMS); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `update governance_policy_state set revision = revision + 1, updated_at_ms = ? where id = 1`, nowMS); err != nil {
		return 0, err
	}
	var revision int64
	if err := tx.QueryRowContext(ctx, `select revision from governance_policy_state where id = 1`).Scan(&revision); err != nil {
		return 0, err
	}
	return revision, nil
}
