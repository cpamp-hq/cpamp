package policystore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"slices"
	"strings"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	ports "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/ports/policystore"
)

type repository struct{ db *sql.DB }

func New(db *sql.DB) ports.Repository { return &repository{db: db} }

func (r *repository) CreatePolicy(ctx context.Context, policy resourcepolicy.QuotaPolicy) error {
	if err := policy.Validate(); err != nil {
		return err
	}
	if policy.Revision != resourcepolicy.InitialRevision || policy.CreatedAtMS != policy.UpdatedAtMS {
		return fmt.Errorf("%w: new policy must start at revision 1 and creation time", resourcepolicy.ErrInvalidPolicy)
	}
	trafficJSON, err := encodeTrafficJSON(policy.Traffic)
	if err != nil {
		return err
	}
	modelAccessJSON, err := encodeModelAccessJSON(policy.ModelAccess)
	if err != nil {
		return err
	}
	ipAccessJSON, err := encodeIPAccessJSON(policy.IPAccess)
	if err != nil {
		return err
	}
	endpointAccessJSON, err := encodeEndpointAccessJSON(policy.EndpointAccess)
	if err != nil {
		return err
	}
	scheduleAccessJSON, err := encodeScheduleAccessJSON(policy.ScheduleAccess)
	if err != nil {
		return err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `insert into gateway_quota_policies
		(id, revision, state, enforcement, action, name, traffic_json, model_access_json, ip_access_json, endpoint_access_json, schedule_access_json, created_at_ms, updated_at_ms)
		values (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, policy.ID, policy.Revision, policy.State,
		policy.Enforcement, policy.Action, policy.Name, trafficJSON, modelAccessJSON, ipAccessJSON, endpointAccessJSON, scheduleAccessJSON, policy.CreatedAtMS, policy.UpdatedAtMS)
	if err != nil {
		return fmt.Errorf("insert policy: %w", err)
	}
	if err := insertPolicyRules(ctx, tx, policy.ID, policy.PolicySpec); err != nil {
		return err
	}
	if err := bumpGovernancePolicyRevisionTx(ctx, tx, policy.UpdatedAtMS); err != nil {
		return fmt.Errorf("bump governance policy revision: %w", err)
	}
	return tx.Commit()
}

func insertPolicyRules(ctx context.Context, tx *sql.Tx, id resourcepolicy.PolicyID, spec resourcepolicy.PolicySpec) error {
	if spec.IsV2() {
		for idx, rule := range spec.Rules {
			_, err := tx.ExecContext(ctx, `insert into gateway_quota_policy_rules_v2
				(policy_id, rule_id, position, metric, limit_value, window_kind, duration_ms, calendar_months, anchor_at_ms, timezone, model_selector, enforcement, action, durability)
				values (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, id, rule.ID, idx, rule.Metric, rule.LimitValue,
				rule.Window.Kind, rule.Window.DurationMS, rule.Window.CalendarMonths,
				rule.Window.AnchorAtMS, rule.Window.Timezone, rule.ModelSelector,
				rule.EffectiveEnforcement(spec.Enforcement),
				rule.EffectiveAction(spec.Action),
				rule.EffectiveDurability())
			if err != nil {
				return fmt.Errorf("insert policy rule v2: %w", err)
			}
		}
		return nil
	}
	for _, rule := range spec.Rules {
		_, err := tx.ExecContext(ctx, `insert into gateway_quota_policy_rules
			(policy_id, metric, limit_value, window_kind, duration_ms, calendar_months, anchor_at_ms, timezone)
			values (?, ?, ?, ?, ?, ?, ?, ?)`, id, rule.Metric, rule.LimitValue,
			rule.Window.Kind, rule.Window.DurationMS, rule.Window.CalendarMonths,
			rule.Window.AnchorAtMS, rule.Window.Timezone)
		if err != nil {
			return fmt.Errorf("insert policy rule: %w", err)
		}
	}
	return nil
}

func (r *repository) LoadPolicy(ctx context.Context, id resourcepolicy.PolicyID) (resourcepolicy.QuotaPolicy, error) {
	if err := id.Validate(); err != nil {
		return resourcepolicy.QuotaPolicy{}, err
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return resourcepolicy.QuotaPolicy{}, err
	}
	defer tx.Rollback()
	p, err := LoadPolicyTx(ctx, tx, id)
	if err != nil {
		return p, err
	}
	return p, tx.Commit()
}

func (r *repository) ListPolicies(ctx context.Context) ([]resourcepolicy.QuotaPolicy, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `select id from gateway_quota_policies order by created_at_ms asc, id asc`)
	if err != nil {
		return nil, err
	}
	var ids []resourcepolicy.PolicyID
	for rows.Next() {
		var id resourcepolicy.PolicyID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	out := make([]resourcepolicy.QuotaPolicy, 0, len(ids))
	for _, id := range ids {
		p, err := LoadPolicyTx(ctx, tx, id)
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

// LoadPolicyTx loads and validates a policy (v1 or v2) inside an existing
// transaction. Exported so read-only snapshot diagnostics can reuse the exact
// same loader within a single transaction.
func LoadPolicyTx(ctx context.Context, tx *sql.Tx, id resourcepolicy.PolicyID) (resourcepolicy.QuotaPolicy, error) {
	var p resourcepolicy.QuotaPolicy
	var rev int64
	var trafficJSON string
	var modelAccessJSON string
	var ipAccessJSON string
	var endpointAccessJSON string
	var scheduleAccessJSON string
	err := tx.QueryRowContext(ctx, `select id, revision, state, enforcement, action, name, traffic_json, model_access_json, ip_access_json, endpoint_access_json, schedule_access_json, created_at_ms, updated_at_ms
		from gateway_quota_policies where id = ?`, id).Scan(&p.ID, &rev, &p.State,
		&p.Enforcement, &p.Action, &p.Name, &trafficJSON, &modelAccessJSON, &ipAccessJSON, &endpointAccessJSON, &scheduleAccessJSON, &p.CreatedAtMS, &p.UpdatedAtMS)
	if errors.Is(err, sql.ErrNoRows) {
		return p, ports.ErrNotFound
	}
	if err != nil {
		return p, err
	}
	p.Revision = resourcepolicy.Revision(rev)
	traffic, err := decodeTrafficJSON(trafficJSON)
	if err != nil {
		return resourcepolicy.QuotaPolicy{}, fmt.Errorf("persisted policy invalid: %w", err)
	}
	p.Traffic = traffic
	modelAccess, err := decodeModelAccessJSON(modelAccessJSON)
	if err != nil {
		return resourcepolicy.QuotaPolicy{}, fmt.Errorf("persisted policy invalid: %w", err)
	}
	p.ModelAccess = modelAccess
	ipAccess, err := decodeIPAccessJSON(ipAccessJSON)
	if err != nil {
		return resourcepolicy.QuotaPolicy{}, fmt.Errorf("persisted policy invalid: %w", err)
	}
	p.IPAccess = ipAccess
	endpointAccess, err := decodeEndpointAccessJSON(endpointAccessJSON)
	if err != nil {
		return resourcepolicy.QuotaPolicy{}, fmt.Errorf("persisted policy invalid: %w", err)
	}
	p.EndpointAccess = endpointAccess
	scheduleAccess, err := decodeScheduleAccessJSON(scheduleAccessJSON)
	if err != nil {
		return resourcepolicy.QuotaPolicy{}, fmt.Errorf("persisted policy invalid: %w", err)
	}
	p.ScheduleAccess = scheduleAccess

	v2Rules, err := loadRulesV2(ctx, tx, id)
	if err != nil {
		return p, err
	}
	v1Rules, err := loadRulesV1(ctx, tx, id)
	if err != nil {
		return p, err
	}
	if len(v2Rules) > 0 && len(v1Rules) > 0 {
		return resourcepolicy.QuotaPolicy{}, fmt.Errorf("persisted policy invalid: mixed v1 and v2 rules for policy %s", id)
	}
	if len(v2Rules) > 0 {
		p.Rules = v2Rules
	} else {
		p.Rules = v1Rules
	}
	if err := p.Validate(); err != nil {
		return resourcepolicy.QuotaPolicy{}, fmt.Errorf("persisted policy invalid: %w", err)
	}
	return p, nil
}

func loadRulesV2(ctx context.Context, tx *sql.Tx, id resourcepolicy.PolicyID) ([]resourcepolicy.QuotaRule, error) {
	rows, err := tx.QueryContext(ctx, `select rule_id, metric, limit_value, window_kind, duration_ms, calendar_months, anchor_at_ms, timezone, model_selector, enforcement, action, durability
		from gateway_quota_policy_rules_v2 where policy_id = ? order by position asc, rule_id asc`, id)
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

func loadRulesV1(ctx context.Context, tx *sql.Tx, id resourcepolicy.PolicyID) ([]resourcepolicy.QuotaRule, error) {
	rows, err := tx.QueryContext(ctx, `select metric, limit_value, window_kind, duration_ms, calendar_months, anchor_at_ms, timezone
		from gateway_quota_policy_rules where policy_id = ? order by metric`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var rules []resourcepolicy.QuotaRule
	for rows.Next() {
		var rule resourcepolicy.QuotaRule
		var duration, months, anchor sql.NullInt64
		if err := rows.Scan(&rule.Metric, &rule.LimitValue, &rule.Window.Kind,
			&duration, &months, &anchor, &rule.Window.Timezone); err != nil {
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

func nextRevision(rev resourcepolicy.Revision, oldMS, nowMS int64) (resourcepolicy.Revision, int64, error) {
	if rev >= math.MaxInt64 || oldMS == math.MaxInt64 || nowMS <= 0 {
		return 0, 0, ports.ErrRevisionOverflow
	}
	if nowMS <= oldMS {
		nowMS = oldMS + 1
	}
	return rev + 1, nowMS, nil
}

func sameTraffic(a, b *resourcepolicy.TrafficSpec) bool {
	if a.IsZero() && b.IsZero() {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.RPM == b.RPM &&
		a.Burst == b.Burst &&
		a.RPS == b.RPS &&
		a.RPSBurst == b.RPSBurst &&
		a.MaxConcurrent == b.MaxConcurrent &&
		a.MaxWSConnections == b.MaxWSConnections &&
		a.MaxRequestBodyBytes == b.MaxRequestBodyBytes &&
		a.QueueMaxDepth == b.QueueMaxDepth &&
		a.QueueTimeoutMs == b.QueueTimeoutMs &&
		a.RPMRuleID == b.RPMRuleID &&
		a.RPSRuleID == b.RPSRuleID &&
		a.ConcurrencyRuleID == b.ConcurrencyRuleID &&
		a.WSConnectionsRuleID == b.WSConnectionsRuleID &&
		a.BodySizeRuleID == b.BodySizeRuleID &&
		slices.Equal(a.ModelLimits, b.ModelLimits)
}

func sameModelAccess(a, b *resourcepolicy.ModelAccessSpec) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.RuleID == b.RuleID &&
		a.Mode == b.Mode &&
		a.DenyReservedPrefixes == b.DenyReservedPrefixes &&
		slices.Equal(a.Models, b.Models)
}

func sameIPAccess(a, b *resourcepolicy.IPAccessSpec) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.RuleID == b.RuleID &&
		a.Mode == b.Mode &&
		slices.Equal(a.CIDRs, b.CIDRs)
}

func sameEndpointAccess(a, b *resourcepolicy.EndpointAccessSpec) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.RuleID == b.RuleID &&
		a.Mode == b.Mode &&
		a.DenyUngovernedSpecialPaths == b.DenyUngovernedSpecialPaths &&
		slices.Equal(a.Protocols, b.Protocols) &&
		slices.Equal(a.Endpoints, b.Endpoints)
}

func sameScheduleAccess(a, b *resourcepolicy.ScheduleAccessSpec) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if a.RuleID != b.RuleID || a.Mode != b.Mode || a.Timezone != b.Timezone || len(a.Windows) != len(b.Windows) {
		return false
	}
	for i := range a.Windows {
		if a.Windows[i].StartMinute != b.Windows[i].StartMinute ||
			a.Windows[i].EndMinute != b.Windows[i].EndMinute ||
			!slices.Equal(a.Windows[i].Days, b.Windows[i].Days) {
			return false
		}
	}
	return true
}

func sameAnomalyIPBan(a, b *resourcepolicy.AnomalyIPBanSpec) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.RuleID == b.RuleID &&
		a.Enabled == b.Enabled &&
		a.FailureThreshold == b.FailureThreshold &&
		a.WindowSeconds == b.WindowSeconds &&
		a.BanDurationSeconds == b.BanDurationSeconds &&
		a.MaxTrackedIPs == b.MaxTrackedIPs &&
		slices.Equal(a.ExemptCIDRs, b.ExemptCIDRs)
}

func normalizeRuleForCompare(r resourcepolicy.QuotaRule, defaultEnf resourcepolicy.Enforcement, defaultAct resourcepolicy.Action) resourcepolicy.QuotaRule {
	r.Enforcement = r.EffectiveEnforcement(defaultEnf)
	r.Action = r.EffectiveAction(defaultAct)
	r.Durability = r.EffectiveDurability()
	return r
}

func sameRules(a, b []resourcepolicy.QuotaRule, defaultEnf resourcepolicy.Enforcement, defaultAct resourcepolicy.Action) bool {
	if len(a) != len(b) {
		return false
	}
	if len(a) == 0 {
		return true
	}
	if a[0].ID != "" || b[0].ID != "" {
		for i := range a {
			if a[i].ID == "" || b[i].ID == "" {
				return false
			}
			if !reflect.DeepEqual(
				normalizeRuleForCompare(a[i], defaultEnf, defaultAct),
				normalizeRuleForCompare(b[i], defaultEnf, defaultAct),
			) {
				return false
			}
		}
		return true
	}
	byMetric := make(map[resourcepolicy.Metric]resourcepolicy.QuotaRule, len(a))
	for _, rule := range a {
		byMetric[rule.Metric] = normalizeRuleForCompare(rule, defaultEnf, defaultAct)
	}
	for _, rule := range b {
		if !reflect.DeepEqual(byMetric[rule.Metric], normalizeRuleForCompare(rule, defaultEnf, defaultAct)) {
			return false
		}
	}
	return true
}

func sameSpec(a, b resourcepolicy.PolicySpec) bool {
	return a.Enforcement == b.Enforcement &&
		a.Action == b.Action &&
		sameTraffic(a.Traffic, b.Traffic) &&
		sameModelAccess(a.ModelAccess, b.ModelAccess) &&
		sameIPAccess(a.IPAccess, b.IPAccess) &&
		sameEndpointAccess(a.EndpointAccess, b.EndpointAccess) &&
		sameScheduleAccess(a.ScheduleAccess, b.ScheduleAccess) &&
		sameRules(a.Rules, b.Rules, a.Enforcement, a.Action)
}

func normalizePersistedSpec(spec resourcepolicy.PolicySpec) resourcepolicy.PolicySpec {
	if spec.IsV2() && len(spec.Rules) > 0 {
		rules := make([]resourcepolicy.QuotaRule, len(spec.Rules))
		for i, r := range spec.Rules {
			rules[i] = normalizeRuleForCompare(r, spec.Enforcement, spec.Action)
		}
		spec.Rules = rules
	}
	if spec.Traffic != nil {
		cp := *spec.Traffic
		if len(cp.ModelLimits) > 0 {
			ml := make([]resourcepolicy.ModelTrafficSpec, len(cp.ModelLimits))
			copy(ml, cp.ModelLimits)
			cp.ModelLimits = ml
		}
		spec.Traffic = &cp
	}
	if spec.ModelAccess != nil {
		cp := *spec.ModelAccess
		models := make([]string, len(cp.Models))
		copy(models, cp.Models)
		cp.Models = models
		spec.ModelAccess = &cp
	}
	if spec.IPAccess != nil {
		cp := *spec.IPAccess
		cidrs := make([]string, len(cp.CIDRs))
		copy(cidrs, cp.CIDRs)
		cp.CIDRs = cidrs
		spec.IPAccess = &cp
	}
	if spec.EndpointAccess != nil {
		cp := *spec.EndpointAccess
		protos := make([]string, len(cp.Protocols))
		copy(protos, cp.Protocols)
		cp.Protocols = protos
		eps := make([]string, len(cp.Endpoints))
		copy(eps, cp.Endpoints)
		cp.Endpoints = eps
		spec.EndpointAccess = &cp
	}
	if spec.ScheduleAccess != nil {
		spec.ScheduleAccess = cloneScheduleAccess(spec.ScheduleAccess)
	}
	return spec
}

func collectRuleIDs(spec resourcepolicy.PolicySpec) map[resourcepolicy.RuleID]struct{} {
	all := spec.AllRuleIDs()
	ids := make(map[resourcepolicy.RuleID]struct{}, len(all))
	for _, id := range all {
		ids[id] = struct{}{}
	}
	return ids
}

func encodeTrafficJSON(traffic *resourcepolicy.TrafficSpec) (string, error) {
	if traffic == nil || traffic.IsZero() {
		return "", nil
	}
	raw, err := json.Marshal(traffic)
	if err != nil {
		return "", fmt.Errorf("marshal policy traffic: %w", err)
	}
	return string(raw), nil
}

func decodeTrafficJSON(raw string) (*resourcepolicy.TrafficSpec, error) {
	if raw == "" {
		return nil, nil
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	var traffic resourcepolicy.TrafficSpec
	if err := dec.Decode(&traffic); err != nil {
		return nil, fmt.Errorf("decode persisted traffic_json: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("decode persisted traffic_json: trailing data")
	}
	if err := traffic.Validate(); err != nil {
		return nil, fmt.Errorf("persisted traffic_json invalid: %w", err)
	}
	return &traffic, nil
}

func encodeModelAccessJSON(ma *resourcepolicy.ModelAccessSpec) (string, error) {
	if ma == nil {
		return "", nil
	}
	normalized := *ma
	if normalized.Models == nil {
		normalized.Models = []string{}
	}
	raw, err := json.Marshal(normalized)
	if err != nil {
		return "", fmt.Errorf("marshal policy model_access: %w", err)
	}
	return string(raw), nil
}

func decodeModelAccessJSON(raw string) (*resourcepolicy.ModelAccessSpec, error) {
	if raw == "" {
		return nil, nil
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	var ma resourcepolicy.ModelAccessSpec
	if err := dec.Decode(&ma); err != nil {
		return nil, fmt.Errorf("decode persisted model_access_json: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("decode persisted model_access_json: trailing data")
	}
	if ma.Models == nil {
		ma.Models = []string{}
	}
	if err := ma.Validate(); err != nil {
		return nil, fmt.Errorf("persisted model_access_json invalid: %w", err)
	}
	return &ma, nil
}

func bumpGovernancePolicyRevisionTx(ctx context.Context, tx *sql.Tx, nowMS int64) error {
	if nowMS < 0 {
		nowMS = 0
	}
	_, err := tx.ExecContext(ctx, `insert into governance_policy_state (id, revision, updated_at_ms)
		values (1, 2, ?)
		on conflict(id) do update set
			revision = revision + 1,
			updated_at_ms = case when excluded.updated_at_ms > updated_at_ms then excluded.updated_at_ms else updated_at_ms end`,
		nowMS)
	return err
}

func (r *repository) ReplacePolicySpec(ctx context.Context, id resourcepolicy.PolicyID, expected resourcepolicy.Revision, spec resourcepolicy.PolicySpec, nowMS int64) (resourcepolicy.QuotaPolicy, error) {
	return r.updatePolicy(ctx, id, expected, nil, spec, nowMS)
}

func (r *repository) UpdatePolicy(ctx context.Context, id resourcepolicy.PolicyID, expected resourcepolicy.Revision, name string, spec resourcepolicy.PolicySpec, nowMS int64) (resourcepolicy.QuotaPolicy, error) {
	return r.updatePolicy(ctx, id, expected, &name, spec, nowMS)
}

func (r *repository) updatePolicy(ctx context.Context, id resourcepolicy.PolicyID, expected resourcepolicy.Revision, nameOverride *string, spec resourcepolicy.PolicySpec, nowMS int64) (resourcepolicy.QuotaPolicy, error) {
	if err := id.Validate(); err != nil {
		return resourcepolicy.QuotaPolicy{}, err
	}
	if nameOverride != nil {
		if err := resourcepolicy.ValidatePolicyName(*nameOverride); err != nil {
			return resourcepolicy.QuotaPolicy{}, err
		}
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return resourcepolicy.QuotaPolicy{}, err
	}
	defer tx.Rollback()
	current, err := LoadPolicyTx(ctx, tx, id)
	if err != nil {
		return resourcepolicy.QuotaPolicy{}, err
	}
	if current.Revision != expected {
		return resourcepolicy.QuotaPolicy{}, ports.ErrRevisionConflict
	}
	if err := spec.Validate(); err != nil {
		return resourcepolicy.QuotaPolicy{}, err
	}
	nextName := current.Name
	if nameOverride != nil {
		nextName = *nameOverride
	}
	newIDs := collectRuleIDs(spec)
	for ruleID := range newIDs {
		var retired bool
		if err := tx.QueryRowContext(ctx, `select exists(select 1 from gateway_quota_policy_retired_rule_ids where policy_id = ? and rule_id = ?)`, id, ruleID).Scan(&retired); err != nil {
			return resourcepolicy.QuotaPolicy{}, err
		}
		if retired {
			return resourcepolicy.QuotaPolicy{}, fmt.Errorf("%w: %s", ports.ErrRuleIDRetired, ruleID)
		}
	}
	if current.Name == nextName && sameSpec(current.PolicySpec, spec) {
		return current, nil
	}
	rev, updated, err := nextRevision(current.Revision, current.UpdatedAtMS, nowMS)
	if err != nil {
		return resourcepolicy.QuotaPolicy{}, err
	}
	trafficJSON, err := encodeTrafficJSON(spec.Traffic)
	if err != nil {
		return resourcepolicy.QuotaPolicy{}, err
	}
	modelAccessJSON, err := encodeModelAccessJSON(spec.ModelAccess)
	if err != nil {
		return resourcepolicy.QuotaPolicy{}, err
	}
	ipAccessJSON, err := encodeIPAccessJSON(spec.IPAccess)
	if err != nil {
		return resourcepolicy.QuotaPolicy{}, err
	}
	endpointAccessJSON, err := encodeEndpointAccessJSON(spec.EndpointAccess)
	if err != nil {
		return resourcepolicy.QuotaPolicy{}, err
	}
	scheduleAccessJSON, err := encodeScheduleAccessJSON(spec.ScheduleAccess)
	if err != nil {
		return resourcepolicy.QuotaPolicy{}, err
	}
	for oldID := range collectRuleIDs(current.PolicySpec) {
		if _, kept := newIDs[oldID]; !kept {
			if _, err := tx.ExecContext(ctx, `insert or ignore into gateway_quota_policy_retired_rule_ids
				(policy_id, rule_id, retired_at_ms) values (?, ?, ?)`, id, oldID, updated); err != nil {
				return resourcepolicy.QuotaPolicy{}, fmt.Errorf("retire rule id: %w", err)
			}
		}
	}
	result, err := tx.ExecContext(ctx, `update gateway_quota_policies
		set revision = ?, enforcement = ?, action = ?, name = ?, traffic_json = ?, model_access_json = ?, ip_access_json = ?, endpoint_access_json = ?, schedule_access_json = ?, updated_at_ms = ?
		where id = ? and revision = ?`, rev, spec.Enforcement, spec.Action, nextName, trafficJSON, modelAccessJSON, ipAccessJSON, endpointAccessJSON, scheduleAccessJSON, updated, id, expected)
	if err != nil {
		return resourcepolicy.QuotaPolicy{}, err
	}
	if err := oneRow(result); err != nil {
		return resourcepolicy.QuotaPolicy{}, err
	}
	if _, err := tx.ExecContext(ctx, `delete from gateway_quota_policy_rules where policy_id = ?`, id); err != nil {
		return resourcepolicy.QuotaPolicy{}, err
	}
	if _, err := tx.ExecContext(ctx, `delete from gateway_quota_policy_rules_v2 where policy_id = ?`, id); err != nil {
		return resourcepolicy.QuotaPolicy{}, err
	}
	if err := insertPolicyRules(ctx, tx, id, spec); err != nil {
		return resourcepolicy.QuotaPolicy{}, err
	}
	if err := bumpGovernancePolicyRevisionTx(ctx, tx, updated); err != nil {
		return resourcepolicy.QuotaPolicy{}, fmt.Errorf("bump governance policy revision: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return resourcepolicy.QuotaPolicy{}, err
	}
	current.Name, current.Revision, current.UpdatedAtMS, current.PolicySpec = nextName, rev, updated, normalizePersistedSpec(spec)
	return current, nil
}

func (r *repository) SetPolicyState(ctx context.Context, id resourcepolicy.PolicyID, expected resourcepolicy.Revision, state resourcepolicy.State, nowMS int64) (resourcepolicy.QuotaPolicy, error) {
	if err := id.Validate(); err != nil {
		return resourcepolicy.QuotaPolicy{}, err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return resourcepolicy.QuotaPolicy{}, err
	}
	defer tx.Rollback()
	current, err := LoadPolicyTx(ctx, tx, id)
	if err != nil {
		return resourcepolicy.QuotaPolicy{}, err
	}
	if current.Revision != expected {
		return resourcepolicy.QuotaPolicy{}, ports.ErrRevisionConflict
	}
	if state != resourcepolicy.StateActive && state != resourcepolicy.StateDisabled {
		return resourcepolicy.QuotaPolicy{}, resourcepolicy.ErrInvalidPolicy
	}
	if current.State == state {
		return current, nil
	}
	rev, updated, err := nextRevision(current.Revision, current.UpdatedAtMS, nowMS)
	if err != nil {
		return resourcepolicy.QuotaPolicy{}, err
	}
	result, err := tx.ExecContext(ctx, `update gateway_quota_policies set state = ?, revision = ?, updated_at_ms = ?
		where id = ? and revision = ?`, state, rev, updated, id, expected)
	if err != nil {
		return resourcepolicy.QuotaPolicy{}, err
	}
	if err := oneRow(result); err != nil {
		return resourcepolicy.QuotaPolicy{}, err
	}
	if err := bumpGovernancePolicyRevisionTx(ctx, tx, updated); err != nil {
		return resourcepolicy.QuotaPolicy{}, fmt.Errorf("bump governance policy revision: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return resourcepolicy.QuotaPolicy{}, err
	}
	current.State, current.Revision, current.UpdatedAtMS = state, rev, updated
	return current, nil
}

func (r *repository) DeletePolicy(ctx context.Context, id resourcepolicy.PolicyID, nowMS int64, conds ...ports.DeletePolicyCondition) error {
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
	current, err := LoadPolicyTx(ctx, tx, id)
	if err != nil {
		return err
	}
	if expectedRev != nil && current.Revision != *expectedRev {
		return ports.ErrRevisionConflict
	}
	var bindingCount int
	if err := tx.QueryRowContext(ctx, `select count(*) from gateway_api_key_policy_bindings where policy_id = ?`, id).Scan(&bindingCount); err != nil {
		return err
	}
	if bindingCount > 0 {
		return ports.ErrPolicyInUse
	}
	var decisionCount int
	if err := tx.QueryRowContext(ctx, `select
		(select count(*) from gateway_quota_decision_events_v1 where policy_id = ?) +
		(select count(*) from gateway_quota_decision_events_v2 where policy_id = ?)`, id, id).Scan(&decisionCount); err != nil {
		return err
	}
	if decisionCount > 0 {
		return fmt.Errorf("%w: policy has historical decision events", ports.ErrPolicyInUse)
	}
	if _, err := tx.ExecContext(ctx, `delete from gateway_quota_policy_rules where policy_id = ?`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `delete from gateway_quota_policy_rules_v2 where policy_id = ?`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `delete from gateway_quota_policy_retired_rule_ids where policy_id = ?`, id); err != nil {
		return err
	}
	var result sql.Result
	if expectedRev != nil {
		result, err = tx.ExecContext(ctx, `delete from gateway_quota_policies where id = ? and revision = ?`, id, *expectedRev)
	} else {
		result, err = tx.ExecContext(ctx, `delete from gateway_quota_policies where id = ?`, id)
	}
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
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

func (r *repository) ListRetiredRuleIDs(ctx context.Context, id resourcepolicy.PolicyID) ([]resourcepolicy.RuleID, error) {
	if err := id.Validate(); err != nil {
		return nil, err
	}
	rows, err := r.db.QueryContext(ctx, `select rule_id from gateway_quota_policy_retired_rule_ids where policy_id = ? order by retired_at_ms asc, rule_id asc`, id)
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

func (r *repository) CountBindingsByPolicy(ctx context.Context, id resourcepolicy.PolicyID) (int, error) {
	if err := id.Validate(); err != nil {
		return 0, err
	}
	var count int
	if err := r.db.QueryRowContext(ctx, `select count(*) from gateway_api_key_policy_bindings where policy_id = ?`, id).Scan(&count); err != nil {
		return 0, err
	}
	return count, nil
}

func oneRow(result sql.Result) error {
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ports.ErrRevisionConflict
	}
	return nil
}

func keyLifecycle(ctx context.Context, tx *sql.Tx, id identity.APIKeyID) error {
	var lifecycle identity.Lifecycle
	err := tx.QueryRowContext(ctx, `select lifecycle from gateway_api_key_identities where id = ?`, id).Scan(&lifecycle)
	if errors.Is(err, sql.ErrNoRows) {
		return ports.ErrNotFound
	}
	if err != nil {
		return err
	}
	if lifecycle == identity.LifecycleSuperseded {
		return ports.ErrSupersededAPIKey
	}
	if lifecycle != identity.LifecycleActive && lifecycle != identity.LifecycleMissing {
		return identity.ErrInvalidLifecycle
	}
	return nil
}

func loadBindingGenerationTx(ctx context.Context, tx *sql.Tx, apiKeyID identity.APIKeyID) (resourcepolicy.Revision, error) {
	var lastRev int64
	err := tx.QueryRowContext(ctx, `select last_revision from gateway_api_key_policy_binding_generations where api_key_id = ?`, apiKeyID).Scan(&lastRev)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return resourcepolicy.Revision(lastRev), nil
}

func recordBindingGenerationTx(ctx context.Context, tx *sql.Tx, apiKeyID identity.APIKeyID, rev resourcepolicy.Revision, nowMS int64) error {
	if rev < 1 {
		return resourcepolicy.ErrInvalidBinding
	}
	if nowMS <= 0 {
		nowMS = 1
	}
	_, err := tx.ExecContext(ctx, `insert into gateway_api_key_policy_binding_generations (api_key_id, last_revision, updated_at_ms)
		values (?, ?, ?)
		on conflict(api_key_id) do update set
			last_revision = case when excluded.last_revision > gateway_api_key_policy_binding_generations.last_revision then excluded.last_revision else gateway_api_key_policy_binding_generations.last_revision end,
			updated_at_ms = case when excluded.updated_at_ms > gateway_api_key_policy_binding_generations.updated_at_ms then excluded.updated_at_ms else gateway_api_key_policy_binding_generations.updated_at_ms end`,
		apiKeyID, int64(rev), nowMS)
	return err
}

func (r *repository) BindAPIKey(ctx context.Context, binding resourcepolicy.PolicyBinding) error {
	if err := binding.Validate(); err != nil {
		return err
	}
	if binding.Revision != resourcepolicy.InitialRevision || binding.CreatedAtMS != binding.UpdatedAtMS {
		return resourcepolicy.ErrInvalidBinding
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := keyLifecycle(ctx, tx, binding.APIKeyID); err != nil {
		return err
	}
	lastGen, err := loadBindingGenerationTx(ctx, tx, binding.APIKeyID)
	if err != nil {
		return err
	}
	if binding.Revision <= lastGen {
		return ports.ErrRevisionConflict
	}
	_, err = tx.ExecContext(ctx, `insert into gateway_api_key_policy_bindings
		(api_key_id, policy_id, revision, enabled, created_at_ms, updated_at_ms)
		values (?, ?, ?, ?, ?, ?)`, binding.APIKeyID, binding.PolicyID, binding.Revision,
		binding.Enabled, binding.CreatedAtMS, binding.UpdatedAtMS)
	if err != nil {
		return err
	}
	if err := recordBindingGenerationTx(ctx, tx, binding.APIKeyID, binding.Revision, binding.UpdatedAtMS); err != nil {
		return fmt.Errorf("record binding generation: %w", err)
	}
	if err := bumpGovernancePolicyRevisionTx(ctx, tx, binding.UpdatedAtMS); err != nil {
		return fmt.Errorf("bump governance policy revision: %w", err)
	}
	return tx.Commit()
}

func (r *repository) UpsertBinding(ctx context.Context, apiKeyID identity.APIKeyID, policyID resourcepolicy.PolicyID, enabled bool, nowMS int64, conds ...ports.BindingCondition) (resourcepolicy.PolicyBinding, error) {
	if err := apiKeyID.Validate(); err != nil {
		return resourcepolicy.PolicyBinding{}, err
	}
	if err := policyID.Validate(); err != nil {
		return resourcepolicy.PolicyBinding{}, err
	}
	if nowMS <= 0 {
		return resourcepolicy.PolicyBinding{}, resourcepolicy.ErrInvalidBinding
	}
	var expectedRev *resourcepolicy.Revision
	var expectedPolicyID *resourcepolicy.PolicyID
	for _, cond := range conds {
		if cond.ExpectedRevision != nil {
			rev := *cond.ExpectedRevision
			expectedRev = &rev
		}
		if cond.ExpectedPolicyID != nil {
			if err := cond.ExpectedPolicyID.Validate(); err != nil {
				return resourcepolicy.PolicyBinding{}, fmt.Errorf("%w: %v", resourcepolicy.ErrInvalidBinding, err)
			}
			pid := *cond.ExpectedPolicyID
			expectedPolicyID = &pid
		}
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return resourcepolicy.PolicyBinding{}, err
	}
	defer tx.Rollback()
	if err := keyLifecycle(ctx, tx, apiKeyID); err != nil {
		return resourcepolicy.PolicyBinding{}, err
	}
	if _, err := LoadPolicyTx(ctx, tx, policyID); err != nil {
		return resourcepolicy.PolicyBinding{}, err
	}
	existing, err := loadBinding(ctx, tx, apiKeyID)
	if errors.Is(err, ports.ErrNotFound) {
		if (expectedRev != nil && *expectedRev != 0) || expectedPolicyID != nil {
			return resourcepolicy.PolicyBinding{}, ports.ErrRevisionConflict
		}
		lastGen, genErr := loadBindingGenerationTx(ctx, tx, apiKeyID)
		if genErr != nil {
			return resourcepolicy.PolicyBinding{}, genErr
		}
		nextRev := resourcepolicy.InitialRevision
		if lastGen >= resourcepolicy.InitialRevision {
			nextRev = lastGen + 1
		}
		binding := resourcepolicy.PolicyBinding{
			APIKeyID:    apiKeyID,
			PolicyID:    policyID,
			Revision:    nextRev,
			Enabled:     enabled,
			CreatedAtMS: nowMS,
			UpdatedAtMS: nowMS,
		}
		if err := binding.Validate(); err != nil {
			return resourcepolicy.PolicyBinding{}, err
		}
		if _, err := tx.ExecContext(ctx, `insert into gateway_api_key_policy_bindings
			(api_key_id, policy_id, revision, enabled, created_at_ms, updated_at_ms)
			values (?, ?, ?, ?, ?, ?)`, binding.APIKeyID, binding.PolicyID, binding.Revision,
			binding.Enabled, binding.CreatedAtMS, binding.UpdatedAtMS); err != nil {
			return resourcepolicy.PolicyBinding{}, err
		}
		if err := recordBindingGenerationTx(ctx, tx, apiKeyID, binding.Revision, binding.UpdatedAtMS); err != nil {
			return resourcepolicy.PolicyBinding{}, fmt.Errorf("record binding generation: %w", err)
		}
		if err := bumpGovernancePolicyRevisionTx(ctx, tx, binding.UpdatedAtMS); err != nil {
			return resourcepolicy.PolicyBinding{}, fmt.Errorf("bump governance policy revision: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return resourcepolicy.PolicyBinding{}, err
		}
		return binding, nil
	}
	if err != nil {
		return resourcepolicy.PolicyBinding{}, err
	}
	if expectedRev != nil && existing.Revision != *expectedRev {
		return resourcepolicy.PolicyBinding{}, ports.ErrRevisionConflict
	}
	if expectedPolicyID != nil && existing.PolicyID != *expectedPolicyID {
		return resourcepolicy.PolicyBinding{}, ports.ErrRevisionConflict
	}
	if existing.PolicyID == policyID && existing.Enabled == enabled {
		return existing, nil
	}
	lastGen, genErr := loadBindingGenerationTx(ctx, tx, apiKeyID)
	if genErr != nil {
		return resourcepolicy.PolicyBinding{}, genErr
	}
	baseRev := existing.Revision
	if lastGen > baseRev {
		baseRev = lastGen
	}
	rev, updated, err := nextRevision(baseRev, existing.UpdatedAtMS, nowMS)
	if err != nil {
		return resourcepolicy.PolicyBinding{}, err
	}
	result, err := tx.ExecContext(ctx, `update gateway_api_key_policy_bindings
		set policy_id = ?, enabled = ?, revision = ?, updated_at_ms = ?
		where api_key_id = ? and revision = ?`, policyID, enabled, rev, updated, apiKeyID, existing.Revision)
	if err != nil {
		return resourcepolicy.PolicyBinding{}, err
	}
	if err := oneRow(result); err != nil {
		return resourcepolicy.PolicyBinding{}, err
	}
	if err := recordBindingGenerationTx(ctx, tx, apiKeyID, rev, updated); err != nil {
		return resourcepolicy.PolicyBinding{}, fmt.Errorf("record binding generation: %w", err)
	}
	if err := bumpGovernancePolicyRevisionTx(ctx, tx, updated); err != nil {
		return resourcepolicy.PolicyBinding{}, fmt.Errorf("bump governance policy revision: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return resourcepolicy.PolicyBinding{}, err
	}
	existing.PolicyID, existing.Enabled, existing.Revision, existing.UpdatedAtMS = policyID, enabled, rev, updated
	return existing, nil
}

func (r *repository) UnbindAPIKey(ctx context.Context, id identity.APIKeyID, nowMS int64, conds ...ports.BindingCondition) error {
	if err := id.Validate(); err != nil {
		return err
	}
	var expectedRev *resourcepolicy.Revision
	var expectedPolicyID *resourcepolicy.PolicyID
	for _, cond := range conds {
		if cond.ExpectedRevision != nil {
			if *cond.ExpectedRevision < 1 {
				return fmt.Errorf("%w: expectedBindingRevision must be >= 1", resourcepolicy.ErrInvalidBinding)
			}
			rev := *cond.ExpectedRevision
			expectedRev = &rev
		}
		if cond.ExpectedPolicyID != nil {
			if err := cond.ExpectedPolicyID.Validate(); err != nil {
				return fmt.Errorf("%w: %v", resourcepolicy.ErrInvalidBinding, err)
			}
			pid := *cond.ExpectedPolicyID
			expectedPolicyID = &pid
		}
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	existing, err := loadBinding(ctx, tx, id)
	if err != nil {
		return err
	}
	if expectedRev != nil && existing.Revision != *expectedRev {
		return ports.ErrRevisionConflict
	}
	if expectedPolicyID != nil && existing.PolicyID != *expectedPolicyID {
		return ports.ErrRevisionConflict
	}
	if err := recordBindingGenerationTx(ctx, tx, id, existing.Revision, nowMS); err != nil {
		return fmt.Errorf("record binding generation: %w", err)
	}
	result, err := tx.ExecContext(ctx, `delete from gateway_api_key_policy_bindings where api_key_id = ? and revision = ?`, id, existing.Revision)
	if err != nil {
		return err
	}
	if err := oneRow(result); err != nil {
		return err
	}
	if err := bumpGovernancePolicyRevisionTx(ctx, tx, nowMS); err != nil {
		return fmt.Errorf("bump governance policy revision: %w", err)
	}
	return tx.Commit()
}

func (r *repository) LoadBinding(ctx context.Context, id identity.APIKeyID) (resourcepolicy.PolicyBinding, error) {
	if err := id.Validate(); err != nil {
		return resourcepolicy.PolicyBinding{}, err
	}
	return loadBinding(ctx, r.db, id)
}

type rowReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func loadBinding(ctx context.Context, reader rowReader, id identity.APIKeyID) (resourcepolicy.PolicyBinding, error) {
	var b resourcepolicy.PolicyBinding
	var rev int64
	err := reader.QueryRowContext(ctx, `select api_key_id, policy_id, revision, enabled, created_at_ms, updated_at_ms
		from gateway_api_key_policy_bindings where api_key_id = ?`, id).Scan(&b.APIKeyID, &b.PolicyID, &rev,
		&b.Enabled, &b.CreatedAtMS, &b.UpdatedAtMS)
	if errors.Is(err, sql.ErrNoRows) {
		return b, ports.ErrNotFound
	}
	if err != nil {
		return b, err
	}
	b.Revision = resourcepolicy.Revision(rev)
	if err := b.Validate(); err != nil {
		return resourcepolicy.PolicyBinding{}, fmt.Errorf("persisted binding invalid: %w", err)
	}
	return b, nil
}

func (r *repository) RebindAPIKey(ctx context.Context, id identity.APIKeyID, expected resourcepolicy.Revision, policyID resourcepolicy.PolicyID, nowMS int64) (resourcepolicy.PolicyBinding, error) {
	if err := id.Validate(); err != nil {
		return resourcepolicy.PolicyBinding{}, err
	}
	if err := policyID.Validate(); err != nil {
		return resourcepolicy.PolicyBinding{}, err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return resourcepolicy.PolicyBinding{}, err
	}
	defer tx.Rollback()
	b, err := loadBinding(ctx, tx, id)
	if err != nil {
		return b, err
	}
	if b.Revision != expected {
		return resourcepolicy.PolicyBinding{}, ports.ErrRevisionConflict
	}
	if err := keyLifecycle(ctx, tx, id); err != nil {
		return resourcepolicy.PolicyBinding{}, err
	}
	if b.PolicyID == policyID {
		return b, nil
	}
	rev, updated, err := nextRevision(b.Revision, b.UpdatedAtMS, nowMS)
	if err != nil {
		return resourcepolicy.PolicyBinding{}, err
	}
	result, err := tx.ExecContext(ctx, `update gateway_api_key_policy_bindings set policy_id = ?, revision = ?, updated_at_ms = ?
		where api_key_id = ? and revision = ?`, policyID, rev, updated, id, expected)
	if err != nil {
		return resourcepolicy.PolicyBinding{}, err
	}
	if err := oneRow(result); err != nil {
		return resourcepolicy.PolicyBinding{}, err
	}
	if err := recordBindingGenerationTx(ctx, tx, id, rev, updated); err != nil {
		return resourcepolicy.PolicyBinding{}, fmt.Errorf("record binding generation: %w", err)
	}
	if err := bumpGovernancePolicyRevisionTx(ctx, tx, updated); err != nil {
		return resourcepolicy.PolicyBinding{}, fmt.Errorf("bump governance policy revision: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return resourcepolicy.PolicyBinding{}, err
	}
	b.PolicyID, b.Revision, b.UpdatedAtMS = policyID, rev, updated
	return b, nil
}

func (r *repository) SetBindingEnabled(ctx context.Context, id identity.APIKeyID, expected resourcepolicy.Revision, enabled bool, nowMS int64) (resourcepolicy.PolicyBinding, error) {
	if err := id.Validate(); err != nil {
		return resourcepolicy.PolicyBinding{}, err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return resourcepolicy.PolicyBinding{}, err
	}
	defer tx.Rollback()
	b, err := loadBinding(ctx, tx, id)
	if err != nil {
		return b, err
	}
	if b.Revision != expected {
		return resourcepolicy.PolicyBinding{}, ports.ErrRevisionConflict
	}
	if b.Enabled == enabled {
		return b, nil
	}
	rev, updated, err := nextRevision(b.Revision, b.UpdatedAtMS, nowMS)
	if err != nil {
		return resourcepolicy.PolicyBinding{}, err
	}
	result, err := tx.ExecContext(ctx, `update gateway_api_key_policy_bindings set enabled = ?, revision = ?, updated_at_ms = ?
		where api_key_id = ? and revision = ?`, enabled, rev, updated, id, expected)
	if err != nil {
		return resourcepolicy.PolicyBinding{}, err
	}
	if err := oneRow(result); err != nil {
		return resourcepolicy.PolicyBinding{}, err
	}
	if err := recordBindingGenerationTx(ctx, tx, id, rev, updated); err != nil {
		return resourcepolicy.PolicyBinding{}, fmt.Errorf("record binding generation: %w", err)
	}
	if err := bumpGovernancePolicyRevisionTx(ctx, tx, updated); err != nil {
		return resourcepolicy.PolicyBinding{}, fmt.Errorf("bump governance policy revision: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return resourcepolicy.PolicyBinding{}, err
	}
	b.Enabled, b.Revision, b.UpdatedAtMS = enabled, rev, updated
	return b, nil
}
