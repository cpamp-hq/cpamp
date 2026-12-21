package policystore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	ports "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/ports/policystore"
)

func encodeIPAccessJSON(ip *resourcepolicy.IPAccessSpec) (string, error) {
	if ip == nil {
		return "", nil
	}
	normalized := *ip
	if normalized.CIDRs == nil {
		normalized.CIDRs = []string{}
	}
	raw, err := json.Marshal(normalized)
	if err != nil {
		return "", fmt.Errorf("marshal policy ip_access: %w", err)
	}
	return string(raw), nil
}

func decodeIPAccessJSON(raw string) (*resourcepolicy.IPAccessSpec, error) {
	if raw == "" {
		return nil, nil
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	var ip resourcepolicy.IPAccessSpec
	if err := dec.Decode(&ip); err != nil {
		return nil, fmt.Errorf("decode persisted ip_access_json: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("decode persisted ip_access_json: trailing data")
	}
	if ip.CIDRs == nil {
		ip.CIDRs = []string{}
	}
	if err := ip.Validate(); err != nil {
		return nil, fmt.Errorf("persisted ip_access_json invalid: %w", err)
	}
	return &ip, nil
}

func encodeEndpointAccessJSON(ep *resourcepolicy.EndpointAccessSpec) (string, error) {
	if ep == nil {
		return "", nil
	}
	raw, err := json.Marshal(ep)
	if err != nil {
		return "", fmt.Errorf("marshal policy endpoint_access: %w", err)
	}
	return string(raw), nil
}

func decodeEndpointAccessJSON(raw string) (*resourcepolicy.EndpointAccessSpec, error) {
	if raw == "" {
		return nil, nil
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	var ep resourcepolicy.EndpointAccessSpec
	if err := dec.Decode(&ep); err != nil {
		return nil, fmt.Errorf("decode persisted endpoint_access_json: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("decode persisted endpoint_access_json: trailing data")
	}
	if err := ep.Validate(); err != nil {
		return nil, fmt.Errorf("persisted endpoint_access_json invalid: %w", err)
	}
	return &ep, nil
}

func encodeScheduleAccessJSON(sa *resourcepolicy.ScheduleAccessSpec) (string, error) {
	if sa == nil {
		return "", nil
	}
	raw, err := json.Marshal(sa)
	if err != nil {
		return "", fmt.Errorf("marshal policy schedule_access: %w", err)
	}
	return string(raw), nil
}

func decodeScheduleAccessJSON(raw string) (*resourcepolicy.ScheduleAccessSpec, error) {
	if raw == "" {
		return nil, nil
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	var sa resourcepolicy.ScheduleAccessSpec
	if err := dec.Decode(&sa); err != nil {
		return nil, fmt.Errorf("decode persisted schedule_access_json: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("decode persisted schedule_access_json: trailing data")
	}
	if err := sa.Validate(); err != nil {
		return nil, fmt.Errorf("persisted schedule_access_json invalid: %w", err)
	}
	return &sa, nil
}

func cloneScheduleAccess(sa *resourcepolicy.ScheduleAccessSpec) *resourcepolicy.ScheduleAccessSpec {
	if sa == nil {
		return nil
	}
	cp := *sa
	if sa.Windows != nil {
		cp.Windows = make([]resourcepolicy.ScheduleWindowSpec, len(sa.Windows))
		for i, w := range sa.Windows {
			cp.Windows[i] = resourcepolicy.ScheduleWindowSpec{
				Days:        append([]int(nil), w.Days...),
				StartMinute: w.StartMinute,
				EndMinute:   w.EndMinute,
			}
		}
	}
	return &cp
}

func encodeGlobalAccessJSON(ga *resourcepolicy.GlobalAccessSpec) (string, error) {
	if ga == nil || ga.IsZero() {
		return "", nil
	}
	raw, err := json.Marshal(ga)
	if err != nil {
		return "", fmt.Errorf("marshal global_access_json: %w", err)
	}
	return string(raw), nil
}

func decodeGlobalAccessJSON(raw string) (*resourcepolicy.GlobalAccessSpec, error) {
	if raw == "" {
		return nil, nil
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	var ga resourcepolicy.GlobalAccessSpec
	if err := dec.Decode(&ga); err != nil {
		return nil, fmt.Errorf("decode persisted global_access_json: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("decode persisted global_access_json: trailing data")
	}
	if err := ga.Validate(); err != nil {
		return nil, fmt.Errorf("persisted global_access_json invalid: %w", err)
	}
	if ga.IsZero() {
		return nil, nil
	}
	return &ga, nil
}

func encodeGlobalTrafficJSON(gt *resourcepolicy.GlobalTrafficSpec) (string, error) {
	if gt == nil || gt.IsZero() {
		return "", nil
	}
	raw, err := json.Marshal(gt)
	if err != nil {
		return "", fmt.Errorf("marshal global_traffic_json: %w", err)
	}
	return string(raw), nil
}

func decodeGlobalTrafficJSON(raw string) (*resourcepolicy.GlobalTrafficSpec, error) {
	if raw == "" {
		return nil, nil
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	var gt resourcepolicy.GlobalTrafficSpec
	if err := dec.Decode(&gt); err != nil {
		return nil, fmt.Errorf("decode persisted global_traffic_json: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("decode persisted global_traffic_json: trailing data")
	}
	if err := gt.Validate(); err != nil {
		return nil, fmt.Errorf("persisted global_traffic_json invalid: %w", err)
	}
	if gt.IsZero() {
		return nil, nil
	}
	return &gt, nil
}

func sameGlobalAccess(a, b *resourcepolicy.GlobalAccessSpec) bool {
	if a.IsZero() && b.IsZero() {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return sameIPAccess(a.IPAccess, b.IPAccess) &&
		sameEndpointAccess(a.EndpointAccess, b.EndpointAccess) &&
		sameScheduleAccess(a.ScheduleAccess, b.ScheduleAccess) &&
		sameAnomalyIPBan(a.AnomalyIPBan, b.AnomalyIPBan)
}

func sameGlobalTraffic(a, b *resourcepolicy.GlobalTrafficSpec) bool {
	if a.IsZero() && b.IsZero() {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func cloneGlobalConfig(cfg resourcepolicy.GlobalGovernanceConfig) resourcepolicy.GlobalGovernanceConfig {
	out := resourcepolicy.GlobalGovernanceConfig{
		Revision:    cfg.Revision,
		UpdatedAtMS: cfg.UpdatedAtMS,
	}
	if cfg.GlobalAccess != nil && !cfg.GlobalAccess.IsZero() {
		ga := resourcepolicy.GlobalAccessSpec{}
		if cfg.GlobalAccess.IPAccess != nil {
			ip := *cfg.GlobalAccess.IPAccess
			ip.CIDRs = append([]string(nil), ip.CIDRs...)
			ga.IPAccess = &ip
		}
		if cfg.GlobalAccess.EndpointAccess != nil {
			ep := *cfg.GlobalAccess.EndpointAccess
			if ep.Protocols != nil {
				ep.Protocols = append([]string(nil), ep.Protocols...)
			}
			if ep.Endpoints != nil {
				ep.Endpoints = append([]string(nil), ep.Endpoints...)
			}
			ga.EndpointAccess = &ep
		}
		if cfg.GlobalAccess.ScheduleAccess != nil {
			ga.ScheduleAccess = cloneScheduleAccess(cfg.GlobalAccess.ScheduleAccess)
		}
		if cfg.GlobalAccess.AnomalyIPBan != nil {
			ab := *cfg.GlobalAccess.AnomalyIPBan
			if ab.ExemptCIDRs != nil {
				ab.ExemptCIDRs = append([]string(nil), ab.ExemptCIDRs...)
			}
			ga.AnomalyIPBan = &ab
		}
		out.GlobalAccess = &ga
	}
	if cfg.GlobalTraffic != nil && !cfg.GlobalTraffic.IsZero() {
		gt := *cfg.GlobalTraffic
		out.GlobalTraffic = &gt
	}
	return out
}

func (r *repository) LoadGlobalConfig(ctx context.Context) (resourcepolicy.GlobalGovernanceConfig, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return resourcepolicy.GlobalGovernanceConfig{}, err
	}
	defer tx.Rollback()
	cfg, err := LoadGlobalConfigTx(ctx, tx)
	if err != nil {
		return resourcepolicy.GlobalGovernanceConfig{}, err
	}
	if err := tx.Commit(); err != nil {
		return resourcepolicy.GlobalGovernanceConfig{}, err
	}
	return cfg, nil
}

// LoadGlobalConfigTx loads the singleton global governance configuration inside an
// existing transaction, returning default revision 1 when no row has been persisted yet.
func LoadGlobalConfigTx(ctx context.Context, tx *sql.Tx) (resourcepolicy.GlobalGovernanceConfig, error) {
	cfg, _, err := loadGlobalConfigWithPresenceTx(ctx, tx)
	return cfg, err
}

func loadGlobalConfigWithPresenceTx(ctx context.Context, tx *sql.Tx) (resourcepolicy.GlobalGovernanceConfig, bool, error) {
	var rev int64
	var accessJSON, trafficJSON string
	var updatedAtMS int64
	err := tx.QueryRowContext(ctx, `select revision, global_access_json, global_traffic_json, updated_at_ms
		from gateway_global_governance_config where id = 1`).Scan(&rev, &accessJSON, &trafficJSON, &updatedAtMS)
	if errors.Is(err, sql.ErrNoRows) {
		return resourcepolicy.GlobalGovernanceConfig{
			Revision: resourcepolicy.InitialRevision,
		}, false, nil
	}
	if err != nil {
		return resourcepolicy.GlobalGovernanceConfig{}, false, err
	}
	ga, err := decodeGlobalAccessJSON(accessJSON)
	if err != nil {
		return resourcepolicy.GlobalGovernanceConfig{}, true, fmt.Errorf("persisted global config invalid: %w", err)
	}
	gt, err := decodeGlobalTrafficJSON(trafficJSON)
	if err != nil {
		return resourcepolicy.GlobalGovernanceConfig{}, true, fmt.Errorf("persisted global config invalid: %w", err)
	}
	cfg := resourcepolicy.GlobalGovernanceConfig{
		Revision:      resourcepolicy.Revision(rev),
		GlobalAccess:  ga,
		GlobalTraffic: gt,
		UpdatedAtMS:   updatedAtMS,
	}
	if err := cfg.Validate(); err != nil {
		return resourcepolicy.GlobalGovernanceConfig{}, true, fmt.Errorf("persisted global config invalid: %w", err)
	}
	return cfg, true, nil
}

func (r *repository) UpdateGlobalConfig(ctx context.Context, next resourcepolicy.GlobalGovernanceConfig, expectedRevision *resourcepolicy.Revision, nowMS int64) (resourcepolicy.GlobalGovernanceConfig, error) {
	if nowMS <= 0 {
		return resourcepolicy.GlobalGovernanceConfig{}, fmt.Errorf("%w: nowMS must be positive", resourcepolicy.ErrInvalidPolicy)
	}
	if next.GlobalAccess != nil {
		if err := next.GlobalAccess.Validate(); err != nil {
			return resourcepolicy.GlobalGovernanceConfig{}, err
		}
		if next.GlobalAccess.IsZero() {
			next.GlobalAccess = nil
		}
	}
	if next.GlobalTraffic != nil {
		if err := next.GlobalTraffic.Validate(); err != nil {
			return resourcepolicy.GlobalGovernanceConfig{}, err
		}
		if next.GlobalTraffic.IsZero() {
			next.GlobalTraffic = nil
		}
	}
	accessJSON, err := encodeGlobalAccessJSON(next.GlobalAccess)
	if err != nil {
		return resourcepolicy.GlobalGovernanceConfig{}, err
	}
	trafficJSON, err := encodeGlobalTrafficJSON(next.GlobalTraffic)
	if err != nil {
		return resourcepolicy.GlobalGovernanceConfig{}, err
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return resourcepolicy.GlobalGovernanceConfig{}, err
	}
	defer tx.Rollback()

	existing, exists, err := loadGlobalConfigWithPresenceTx(ctx, tx)
	if err != nil {
		return resourcepolicy.GlobalGovernanceConfig{}, err
	}
	if expectedRevision != nil && existing.Revision != *expectedRevision {
		return resourcepolicy.GlobalGovernanceConfig{}, ports.ErrRevisionConflict
	}
	newIDs := make(map[resourcepolicy.RuleID]struct{}, 4)
	for _, ruleID := range next.GlobalAccess.AllRuleIDs() {
		newIDs[ruleID] = struct{}{}
		var retired bool
		if err := tx.QueryRowContext(ctx, `select exists(select 1 from gateway_global_governance_retired_rule_ids where rule_id = ?)`, ruleID).Scan(&retired); err != nil {
			return resourcepolicy.GlobalGovernanceConfig{}, err
		}
		if retired {
			return resourcepolicy.GlobalGovernanceConfig{}, fmt.Errorf("%w: %s", ports.ErrRuleIDRetired, ruleID)
		}
	}
	if sameGlobalAccess(existing.GlobalAccess, next.GlobalAccess) && sameGlobalTraffic(existing.GlobalTraffic, next.GlobalTraffic) {
		return cloneGlobalConfig(existing), nil
	}
	rev, updated, err := nextRevision(existing.Revision, existing.UpdatedAtMS, nowMS)
	if err != nil {
		return resourcepolicy.GlobalGovernanceConfig{}, err
	}
	for _, oldRuleID := range existing.GlobalAccess.AllRuleIDs() {
		if _, kept := newIDs[oldRuleID]; !kept {
			if _, err := tx.ExecContext(ctx, `insert or ignore into gateway_global_governance_retired_rule_ids
				(rule_id, retired_at_ms) values (?, ?)`, oldRuleID, updated); err != nil {
				return resourcepolicy.GlobalGovernanceConfig{}, fmt.Errorf("retire global rule id: %w", err)
			}
		}
	}
	if !exists {
		if _, err := tx.ExecContext(ctx, `insert into gateway_global_governance_config
			(id, revision, global_access_json, global_traffic_json, updated_at_ms)
			values (1, ?, ?, ?, ?)`, int64(rev), accessJSON, trafficJSON, updated); err != nil {
			return resourcepolicy.GlobalGovernanceConfig{}, ports.ErrRevisionConflict
		}
	} else {
		res, err := tx.ExecContext(ctx, `update gateway_global_governance_config
			set revision = ?, global_access_json = ?, global_traffic_json = ?, updated_at_ms = ?
			where id = 1 and revision = ?`, int64(rev), accessJSON, trafficJSON, updated, int64(existing.Revision))
		if err != nil {
			return resourcepolicy.GlobalGovernanceConfig{}, err
		}
		if err := oneRow(res); err != nil {
			return resourcepolicy.GlobalGovernanceConfig{}, err
		}
	}
	if err := bumpGovernancePolicyRevisionTx(ctx, tx, updated); err != nil {
		return resourcepolicy.GlobalGovernanceConfig{}, fmt.Errorf("bump governance policy revision: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return resourcepolicy.GlobalGovernanceConfig{}, err
	}
	return cloneGlobalConfig(resourcepolicy.GlobalGovernanceConfig{
		Revision:      rev,
		GlobalAccess:  next.GlobalAccess,
		GlobalTraffic: next.GlobalTraffic,
		UpdatedAtMS:   updated,
	}), nil
}

func (r *repository) CreatePool(ctx context.Context, pool resourcepolicy.SharedQuotaPool) error {
	if err := pool.Validate(); err != nil {
		return err
	}
	if pool.Revision != resourcepolicy.InitialRevision || pool.CreatedAtMS != pool.UpdatedAtMS {
		return fmt.Errorf("%w: new pool must start at revision 1 and creation time", resourcepolicy.ErrInvalidPolicy)
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `insert into gateway_shared_quota_pools
		(id, name, revision, state, created_at_ms, updated_at_ms)
		values (?, ?, ?, ?, ?, ?)`, pool.ID, pool.Name, int64(pool.Revision), pool.State, pool.CreatedAtMS, pool.UpdatedAtMS); err != nil {
		return fmt.Errorf("insert pool: %w", err)
	}
	if err := insertPoolRulesTx(ctx, tx, pool.ID, pool.Rules); err != nil {
		return err
	}
	if err := bumpGovernancePolicyRevisionTx(ctx, tx, pool.UpdatedAtMS); err != nil {
		return fmt.Errorf("bump governance policy revision: %w", err)
	}
	return tx.Commit()
}

func insertPoolRulesTx(ctx context.Context, tx *sql.Tx, poolID resourcepolicy.PoolID, rules []resourcepolicy.QuotaRule) error {
	for idx, rule := range rules {
		_, err := tx.ExecContext(ctx, `insert into gateway_shared_quota_pool_rules
			(pool_id, rule_id, position, metric, limit_value, window_kind, duration_ms, calendar_months, anchor_at_ms, timezone, model_selector, enforcement, action, durability)
			values (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			poolID, rule.ID, idx, rule.Metric, rule.LimitValue,
			rule.Window.Kind, rule.Window.DurationMS, rule.Window.CalendarMonths,
			rule.Window.AnchorAtMS, rule.Window.Timezone, rule.ModelSelector,
			rule.EffectiveEnforcement(resourcepolicy.EnforcementSoft),
			rule.EffectiveAction(resourcepolicy.ActionReject),
			rule.EffectiveDurability())
		if err != nil {
			return fmt.Errorf("insert pool rule: %w", err)
		}
	}
	return nil
}

func (r *repository) LoadPool(ctx context.Context, id resourcepolicy.PoolID) (resourcepolicy.SharedQuotaPool, error) {
	if err := id.Validate(); err != nil {
		return resourcepolicy.SharedQuotaPool{}, err
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return resourcepolicy.SharedQuotaPool{}, err
	}
	defer tx.Rollback()
	p, err := LoadPoolTx(ctx, tx, id)
	if err != nil {
		return resourcepolicy.SharedQuotaPool{}, err
	}
	if err := tx.Commit(); err != nil {
		return resourcepolicy.SharedQuotaPool{}, err
	}
	return p, nil
}

func LoadPoolTx(ctx context.Context, tx *sql.Tx, id resourcepolicy.PoolID) (resourcepolicy.SharedQuotaPool, error) {
	var p resourcepolicy.SharedQuotaPool
	var rev int64
	err := tx.QueryRowContext(ctx, `select id, name, revision, state, created_at_ms, updated_at_ms
		from gateway_shared_quota_pools where id = ?`, id).
		Scan(&p.ID, &p.Name, &rev, &p.State, &p.CreatedAtMS, &p.UpdatedAtMS)
	if errors.Is(err, sql.ErrNoRows) {
		return resourcepolicy.SharedQuotaPool{}, ports.ErrNotFound
	}
	if err != nil {
		return resourcepolicy.SharedQuotaPool{}, err
	}
	p.Revision = resourcepolicy.Revision(rev)
	rules, err := loadPoolRulesTx(ctx, tx, id)
	if err != nil {
		return resourcepolicy.SharedQuotaPool{}, err
	}
	p.Rules = rules
	if err := p.Validate(); err != nil {
		return resourcepolicy.SharedQuotaPool{}, fmt.Errorf("persisted pool invalid: %w", err)
	}
	return p, nil
}

func loadPoolRulesTx(ctx context.Context, tx *sql.Tx, poolID resourcepolicy.PoolID) ([]resourcepolicy.QuotaRule, error) {
	rows, err := tx.QueryContext(ctx, `select rule_id, metric, limit_value, window_kind, duration_ms, calendar_months, anchor_at_ms, timezone, model_selector, enforcement, action, durability
		from gateway_shared_quota_pool_rules where pool_id = ? order by position asc, rule_id asc`, poolID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var rules []resourcepolicy.QuotaRule
	for rows.Next() {
		var rule resourcepolicy.QuotaRule
		var duration, months, anchor sql.NullInt64
		if err := rows.Scan(&rule.ID, &rule.Metric, &rule.LimitValue, &rule.Window.Kind,
			&duration, &months, &anchor, &rule.Window.Timezone, &rule.ModelSelector,
			&rule.Enforcement, &rule.Action, &rule.Durability); err != nil {
			return nil, err
		}
		if duration.Valid {
			rule.Window.DurationMS = &duration.Int64
		}
		if months.Valid {
			rule.Window.CalendarMonths = &months.Int64
		}
		if anchor.Valid {
			rule.Window.AnchorAtMS = &anchor.Int64
		}
		rules = append(rules, rule)
	}
	return rules, rows.Err()
}

func (r *repository) ListPools(ctx context.Context) ([]resourcepolicy.SharedQuotaPool, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `select id from gateway_shared_quota_pools order by created_at_ms asc, id asc`)
	if err != nil {
		return nil, err
	}
	var ids []resourcepolicy.PoolID
	for rows.Next() {
		var id resourcepolicy.PoolID
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return nil, err
	}
	out := make([]resourcepolicy.SharedQuotaPool, 0, len(ids))
	for _, id := range ids {
		p, err := LoadPoolTx(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

func (r *repository) UpdatePool(ctx context.Context, id resourcepolicy.PoolID, expected resourcepolicy.Revision, name string, rules []resourcepolicy.QuotaRule, nowMS int64) (resourcepolicy.SharedQuotaPool, error) {
	if err := id.Validate(); err != nil {
		return resourcepolicy.SharedQuotaPool{}, err
	}
	if err := resourcepolicy.ValidatePoolName(name); err != nil {
		return resourcepolicy.SharedQuotaPool{}, err
	}
	if len(rules) < 1 || len(rules) > resourcepolicy.MaxPoolRules {
		return resourcepolicy.SharedQuotaPool{}, fmt.Errorf("%w: shared pool requires 1 to %d rules", resourcepolicy.ErrInvalidPolicy, resourcepolicy.MaxPoolRules)
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return resourcepolicy.SharedQuotaPool{}, err
	}
	defer tx.Rollback()
	current, err := LoadPoolTx(ctx, tx, id)
	if err != nil {
		return resourcepolicy.SharedQuotaPool{}, err
	}
	if current.Revision != expected {
		return resourcepolicy.SharedQuotaPool{}, ports.ErrRevisionConflict
	}
	candidate := current
	candidate.Name = name
	candidate.Rules = rules
	if err := candidate.Validate(); err != nil {
		return resourcepolicy.SharedQuotaPool{}, err
	}

	newIDs := make(map[resourcepolicy.RuleID]struct{}, len(rules))
	for _, rule := range rules {
		newIDs[rule.ID] = struct{}{}
		var retired bool
		if err := tx.QueryRowContext(ctx, `select exists(select 1 from gateway_shared_quota_pool_retired_rule_ids where pool_id = ? and rule_id = ?)`, id, rule.ID).Scan(&retired); err != nil {
			return resourcepolicy.SharedQuotaPool{}, err
		}
		if retired {
			return resourcepolicy.SharedQuotaPool{}, fmt.Errorf("%w: %s", ports.ErrRuleIDRetired, rule.ID)
		}
	}
	if current.Name == name && sameRules(current.Rules, rules, resourcepolicy.EnforcementSoft, resourcepolicy.ActionReject) {
		return current, nil
	}
	rev, updated, err := nextRevision(current.Revision, current.UpdatedAtMS, nowMS)
	if err != nil {
		return resourcepolicy.SharedQuotaPool{}, err
	}
	for _, oldRule := range current.Rules {
		if _, kept := newIDs[oldRule.ID]; !kept {
			if _, err := tx.ExecContext(ctx, `insert or ignore into gateway_shared_quota_pool_retired_rule_ids
				(pool_id, rule_id, retired_at_ms) values (?, ?, ?)`, id, oldRule.ID, updated); err != nil {
				return resourcepolicy.SharedQuotaPool{}, fmt.Errorf("retire pool rule id: %w", err)
			}
		}
	}
	res, err := tx.ExecContext(ctx, `update gateway_shared_quota_pools
		set revision = ?, name = ?, updated_at_ms = ?
		where id = ? and revision = ?`, int64(rev), name, updated, id, int64(expected))
	if err != nil {
		return resourcepolicy.SharedQuotaPool{}, err
	}
	if err := oneRow(res); err != nil {
		return resourcepolicy.SharedQuotaPool{}, err
	}
	if _, err := tx.ExecContext(ctx, `delete from gateway_shared_quota_pool_rules where pool_id = ?`, id); err != nil {
		return resourcepolicy.SharedQuotaPool{}, err
	}
	if err := insertPoolRulesTx(ctx, tx, id, rules); err != nil {
		return resourcepolicy.SharedQuotaPool{}, err
	}
	if err := bumpGovernancePolicyRevisionTx(ctx, tx, updated); err != nil {
		return resourcepolicy.SharedQuotaPool{}, fmt.Errorf("bump governance policy revision: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return resourcepolicy.SharedQuotaPool{}, err
	}
	normRules := make([]resourcepolicy.QuotaRule, len(rules))
	for i, rule := range rules {
		normRules[i] = normalizeRuleForCompare(rule, resourcepolicy.EnforcementSoft, resourcepolicy.ActionReject)
	}
	current.Name = name
	current.Revision = rev
	current.UpdatedAtMS = updated
	current.Rules = normRules
	return current, nil
}

func (r *repository) SetPoolState(ctx context.Context, id resourcepolicy.PoolID, expected resourcepolicy.Revision, state resourcepolicy.State, nowMS int64) (resourcepolicy.SharedQuotaPool, error) {
	if err := id.Validate(); err != nil {
		return resourcepolicy.SharedQuotaPool{}, err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return resourcepolicy.SharedQuotaPool{}, err
	}
	defer tx.Rollback()
	current, err := LoadPoolTx(ctx, tx, id)
	if err != nil {
		return resourcepolicy.SharedQuotaPool{}, err
	}
	if current.Revision != expected {
		return resourcepolicy.SharedQuotaPool{}, ports.ErrRevisionConflict
	}
	if state != resourcepolicy.StateActive && state != resourcepolicy.StateDisabled {
		return resourcepolicy.SharedQuotaPool{}, resourcepolicy.ErrInvalidPolicy
	}
	if current.State == state {
		return current, nil
	}
	rev, updated, err := nextRevision(current.Revision, current.UpdatedAtMS, nowMS)
	if err != nil {
		return resourcepolicy.SharedQuotaPool{}, err
	}
	res, err := tx.ExecContext(ctx, `update gateway_shared_quota_pools set state = ?, revision = ?, updated_at_ms = ?
		where id = ? and revision = ?`, state, int64(rev), updated, id, int64(expected))
	if err != nil {
		return resourcepolicy.SharedQuotaPool{}, err
	}
	if err := oneRow(res); err != nil {
		return resourcepolicy.SharedQuotaPool{}, err
	}
	if err := bumpGovernancePolicyRevisionTx(ctx, tx, updated); err != nil {
		return resourcepolicy.SharedQuotaPool{}, fmt.Errorf("bump governance policy revision: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return resourcepolicy.SharedQuotaPool{}, err
	}
	current.State = state
	current.Revision = rev
	current.UpdatedAtMS = updated
	return current, nil
}

func (r *repository) DeletePool(ctx context.Context, id resourcepolicy.PoolID, nowMS int64, conds ...ports.DeletePoolCondition) error {
	if err := id.Validate(); err != nil {
		return err
	}
	var expectedRev *resourcepolicy.Revision
	for _, cond := range conds {
		if cond.ExpectedRevision != nil {
			if *cond.ExpectedRevision < 1 {
				return fmt.Errorf("%w: expectedRevision must be >= 1", resourcepolicy.ErrInvalidPolicy)
			}
			rev := *cond.ExpectedRevision
			expectedRev = &rev
		}
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	current, err := LoadPoolTx(ctx, tx, id)
	if err != nil {
		return err
	}
	if expectedRev != nil && current.Revision != *expectedRev {
		return ports.ErrRevisionConflict
	}
	var memberCount int
	if err := tx.QueryRowContext(ctx, `select count(*) from gateway_shared_quota_pool_memberships where pool_id = ?`, id).Scan(&memberCount); err != nil {
		return err
	}
	if memberCount > 0 {
		return ports.ErrPoolInUse
	}
	if _, err := tx.ExecContext(ctx, `delete from gateway_shared_quota_pool_rules where pool_id = ?`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `delete from gateway_shared_quota_pool_retired_rule_ids where pool_id = ?`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `delete from gateway_shared_quota_pool_membership_history where pool_id = ?`, id); err != nil {
		return err
	}
	var res sql.Result
	if expectedRev != nil {
		res, err = tx.ExecContext(ctx, `delete from gateway_shared_quota_pools where id = ? and revision = ?`, id, int64(*expectedRev))
	} else {
		res, err = tx.ExecContext(ctx, `delete from gateway_shared_quota_pools where id = ?`, id)
	}
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		if expectedRev != nil {
			return ports.ErrRevisionConflict
		}
		return ports.ErrNotFound
	}
	if err := bumpGovernancePolicyRevisionTx(ctx, tx, nowMS); err != nil {
		return fmt.Errorf("bump governance policy revision: %w", err)
	}
	return tx.Commit()
}

func (r *repository) ListRetiredPoolRuleIDs(ctx context.Context, id resourcepolicy.PoolID) ([]resourcepolicy.RuleID, error) {
	if err := id.Validate(); err != nil {
		return nil, err
	}
	rows, err := r.db.QueryContext(ctx, `select rule_id from gateway_shared_quota_pool_retired_rule_ids where pool_id = ? order by retired_at_ms asc, rule_id asc`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []resourcepolicy.RuleID
	for rows.Next() {
		var ruleID resourcepolicy.RuleID
		if err := rows.Scan(&ruleID); err != nil {
			return nil, err
		}
		ids = append(ids, ruleID)
	}
	return ids, rows.Err()
}

func (r *repository) AddPoolMember(ctx context.Context, poolID resourcepolicy.PoolID, apiKeyID identity.APIKeyID, nowMS int64) (resourcepolicy.PoolMembership, bool, error) {
	if err := poolID.Validate(); err != nil {
		return resourcepolicy.PoolMembership{}, false, err
	}
	if err := apiKeyID.Validate(); err != nil {
		return resourcepolicy.PoolMembership{}, false, err
	}
	if nowMS <= 0 {
		return resourcepolicy.PoolMembership{}, false, fmt.Errorf("%w: nowMS must be positive", resourcepolicy.ErrInvalidPolicy)
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return resourcepolicy.PoolMembership{}, false, err
	}
	defer tx.Rollback()

	if _, err := LoadPoolTx(ctx, tx, poolID); err != nil {
		return resourcepolicy.PoolMembership{}, false, err
	}
	if err := keyLifecycle(ctx, tx, apiKeyID); err != nil {
		return resourcepolicy.PoolMembership{}, false, err
	}

	var existingCreatedAt int64
	err = tx.QueryRowContext(ctx, `select created_at_ms from gateway_shared_quota_pool_memberships where pool_id = ? and api_key_id = ?`, poolID, apiKeyID).Scan(&existingCreatedAt)
	if err == nil {
		return resourcepolicy.PoolMembership{
			PoolID:      poolID,
			APIKeyID:    apiKeyID,
			CreatedAtMS: existingCreatedAt,
		}, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return resourcepolicy.PoolMembership{}, false, err
	}

	var keyPoolCount int
	if err := tx.QueryRowContext(ctx, `select count(*) from gateway_shared_quota_pool_memberships where api_key_id = ?`, apiKeyID).Scan(&keyPoolCount); err != nil {
		return resourcepolicy.PoolMembership{}, false, err
	}
	if keyPoolCount >= resourcepolicy.MaxPoolsPerKey {
		return resourcepolicy.PoolMembership{}, false, fmt.Errorf("%w: api key already belongs to %d pools (max %d)", ports.ErrPoolLimitExceeded, keyPoolCount, resourcepolicy.MaxPoolsPerKey)
	}

	var poolMemberCount int
	if err := tx.QueryRowContext(ctx, `select count(*) from gateway_shared_quota_pool_memberships where pool_id = ?`, poolID).Scan(&poolMemberCount); err != nil {
		return resourcepolicy.PoolMembership{}, false, err
	}
	if poolMemberCount >= resourcepolicy.MaxMembersPerPool {
		return resourcepolicy.PoolMembership{}, false, fmt.Errorf("%w: pool already has %d members (max %d)", ports.ErrPoolLimitExceeded, poolMemberCount, resourcepolicy.MaxMembersPerPool)
	}

	membership := resourcepolicy.PoolMembership{
		PoolID:      poolID,
		APIKeyID:    apiKeyID,
		CreatedAtMS: nowMS,
	}
	if err := membership.Validate(); err != nil {
		return resourcepolicy.PoolMembership{}, false, err
	}
	if _, err := tx.ExecContext(ctx, `insert into gateway_shared_quota_pool_memberships (pool_id, api_key_id, created_at_ms) values (?, ?, ?)`,
		poolID, apiKeyID, nowMS); err != nil {
		return resourcepolicy.PoolMembership{}, false, err
	}
	if _, err := tx.ExecContext(ctx, `insert into gateway_shared_quota_pool_membership_history (pool_id, api_key_id, joined_at_ms, left_at_ms)
		select ?, ?, ?, null
		where not exists (
			select 1 from gateway_shared_quota_pool_membership_history
			where pool_id = ? and api_key_id = ? and left_at_ms is null
		)`, poolID, apiKeyID, nowMS, poolID, apiKeyID); err != nil {
		return resourcepolicy.PoolMembership{}, false, err
	}
	if err := bumpGovernancePolicyRevisionTx(ctx, tx, nowMS); err != nil {
		return resourcepolicy.PoolMembership{}, false, fmt.Errorf("bump governance policy revision: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return resourcepolicy.PoolMembership{}, false, err
	}
	return membership, true, nil
}

func (r *repository) RemovePoolMember(ctx context.Context, poolID resourcepolicy.PoolID, apiKeyID identity.APIKeyID, nowMS int64) error {
	if err := poolID.Validate(); err != nil {
		return err
	}
	if err := apiKeyID.Validate(); err != nil {
		return err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var joinedAtMS int64
	err = tx.QueryRowContext(ctx, `select created_at_ms from gateway_shared_quota_pool_memberships where pool_id = ? and api_key_id = ?`, poolID, apiKeyID).Scan(&joinedAtMS)
	if errors.Is(err, sql.ErrNoRows) {
		return ports.ErrNotFound
	}
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `delete from gateway_shared_quota_pool_memberships where pool_id = ? and api_key_id = ?`, poolID, apiKeyID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ports.ErrNotFound
	}
	leftAtMS := nowMS
	if leftAtMS <= 0 {
		leftAtMS = time.Now().UnixMilli()
	}
	histRes, err := tx.ExecContext(ctx, `update gateway_shared_quota_pool_membership_history
		set left_at_ms = case when ? >= joined_at_ms then ? else joined_at_ms end
		where pool_id = ? and api_key_id = ? and left_at_ms is null`, leftAtMS, leftAtMS, poolID, apiKeyID)
	if err != nil {
		return err
	}
	histUpdated, err := histRes.RowsAffected()
	if err != nil {
		return err
	}
	if histUpdated == 0 && joinedAtMS > 0 {
		closedAt := leftAtMS
		if closedAt < joinedAtMS {
			closedAt = joinedAtMS
		}
		if _, err := tx.ExecContext(ctx, `insert into gateway_shared_quota_pool_membership_history (pool_id, api_key_id, joined_at_ms, left_at_ms)
			values (?, ?, ?, ?)`, poolID, apiKeyID, joinedAtMS, closedAt); err != nil {
			return err
		}
	}
	if err := bumpGovernancePolicyRevisionTx(ctx, tx, nowMS); err != nil {
		return fmt.Errorf("bump governance policy revision: %w", err)
	}
	return tx.Commit()
}

func (r *repository) ListPoolMembers(ctx context.Context, poolID resourcepolicy.PoolID) ([]identity.APIKeyID, error) {
	if err := poolID.Validate(); err != nil {
		return nil, err
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	members, err := ListPoolMembersTx(ctx, tx, poolID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return members, nil
}

func ListPoolMembersTx(ctx context.Context, tx *sql.Tx, poolID resourcepolicy.PoolID) ([]identity.APIKeyID, error) {
	rows, err := tx.QueryContext(ctx, `select api_key_id from gateway_shared_quota_pool_memberships where pool_id = ? order by created_at_ms asc, api_key_id asc`, poolID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var members []identity.APIKeyID
	for rows.Next() {
		var id identity.APIKeyID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		members = append(members, id)
	}
	return members, rows.Err()
}

// PoolMembershipInterval records one historical or open membership interval
// for a key within a Shared Quota Pool. LeftAtMS == 0 indicates an open row.
type PoolMembershipInterval struct {
	APIKeyID           identity.APIKeyID
	JoinedAtMS         int64
	LeftAtMS           int64
	ClosedByRevocation bool
}

// ListPoolMembershipHistoryTx returns all recorded membership intervals for
// poolID ordered chronologically by insertion id.
func ListPoolMembershipHistoryTx(ctx context.Context, tx *sql.Tx, poolID resourcepolicy.PoolID) ([]PoolMembershipInterval, error) {
	rows, err := tx.QueryContext(ctx, `select api_key_id, joined_at_ms, coalesce(left_at_ms, 0), coalesce(closed_by_revocation, 0)
		from gateway_shared_quota_pool_membership_history
		where pool_id = ?
		order by id asc`, poolID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var intervals []PoolMembershipInterval
	for rows.Next() {
		var item PoolMembershipInterval
		var closedByRev int
		if err := rows.Scan(&item.APIKeyID, &item.JoinedAtMS, &item.LeftAtMS, &closedByRev); err != nil {
			return nil, err
		}
		item.ClosedByRevocation = closedByRev != 0
		intervals = append(intervals, item)
	}
	return intervals, rows.Err()
}

func (r *repository) ListKeyPools(ctx context.Context, apiKeyID identity.APIKeyID) ([]resourcepolicy.SharedQuotaPool, error) {
	if err := apiKeyID.Validate(); err != nil {
		return nil, err
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	pools, err := ListKeyPoolsTx(ctx, tx, apiKeyID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return pools, nil
}

func ListKeyPoolsTx(ctx context.Context, tx *sql.Tx, apiKeyID identity.APIKeyID) ([]resourcepolicy.SharedQuotaPool, error) {
	rows, err := tx.QueryContext(ctx, `select p.id
		from gateway_shared_quota_pools p
		join gateway_shared_quota_pool_memberships m on m.pool_id = p.id
		where m.api_key_id = ?
		order by p.created_at_ms asc, p.id asc`, apiKeyID)
	if err != nil {
		return nil, err
	}
	var ids []resourcepolicy.PoolID
	for rows.Next() {
		var id resourcepolicy.PoolID
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return nil, err
	}
	out := make([]resourcepolicy.SharedQuotaPool, 0, len(ids))
	for _, id := range ids {
		p, err := LoadPoolTx(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

func (r *repository) CountPoolMembers(ctx context.Context, poolID resourcepolicy.PoolID) (int, error) {
	if err := poolID.Validate(); err != nil {
		return 0, err
	}
	var count int
	if err := r.db.QueryRowContext(ctx, `select count(*) from gateway_shared_quota_pool_memberships where pool_id = ?`, poolID).Scan(&count); err != nil {
		return 0, err
	}
	return count, nil
}

// FirstUseBasis computes the canonical basis key for gateway_quota_first_use_anchors.
func FirstUseBasis(modelSelector string) string {
	if modelSelector == "" {
		return "all"
	}
	return "model:" + modelSelector
}

func validateFirstUseSubject(subjectType, subjectID, basis string) error {
	switch subjectType {
	case "key":
		if _, err := identity.ParseAPIKeyID(subjectID); err != nil {
			return err
		}
	case "pool":
		if _, err := resourcepolicy.ParsePoolID(subjectID); err != nil {
			return err
		}
	default:
		return fmt.Errorf("%w: unsupported first_use subjectType %q", resourcepolicy.ErrInvalidPolicy, subjectType)
	}
	if strings.TrimSpace(basis) == "" {
		return fmt.Errorf("%w: first_use basis must not be empty", resourcepolicy.ErrInvalidPolicy)
	}
	return nil
}

func LoadFirstUseAnchorTx(ctx context.Context, tx *sql.Tx, subjectType string, subjectID string, basis string) (int64, bool, error) {
	if err := validateFirstUseSubject(subjectType, subjectID, basis); err != nil {
		return 0, false, err
	}
	var anchor int64
	err := tx.QueryRowContext(ctx, `select first_used_at_ms from gateway_quota_first_use_anchors
		where subject_type = ? and subject_id = ? and basis = ?`, subjectType, subjectID, basis).Scan(&anchor)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return anchor, true, nil
}

// EnsureFirstUseAnchorTx persists an immutable first_use anchor if one is not
// yet present, returning the authoritative stored first_used_at_ms.
func EnsureFirstUseAnchorTx(ctx context.Context, tx *sql.Tx, subjectType string, subjectID string, basis string, firstUsedAtMS int64, recordedAtMS int64) (int64, error) {
	if err := validateFirstUseSubject(subjectType, subjectID, basis); err != nil {
		return 0, err
	}
	if firstUsedAtMS <= 0 || recordedAtMS <= 0 {
		return 0, fmt.Errorf("%w: first_use anchor timestamps must be positive", resourcepolicy.ErrInvalidPolicy)
	}
	if _, err := tx.ExecContext(ctx, `insert or ignore into gateway_quota_first_use_anchors
		(subject_type, subject_id, basis, first_used_at_ms, recorded_at_ms)
		values (?, ?, ?, ?, ?)`, subjectType, subjectID, basis, firstUsedAtMS, recordedAtMS); err != nil {
		return 0, err
	}
	anchor, ok, err := LoadFirstUseAnchorTx(ctx, tx, subjectType, subjectID, basis)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, ports.ErrNotFound
	}
	return anchor, nil
}

func (r *repository) EnsureFirstUseAnchor(ctx context.Context, subjectType string, subjectID string, basis string, firstUsedAtMS int64, recordedAtMS int64) (int64, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	anchor, err := EnsureFirstUseAnchorTx(ctx, tx, subjectType, subjectID, basis, firstUsedAtMS, recordedAtMS)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return anchor, nil
}
