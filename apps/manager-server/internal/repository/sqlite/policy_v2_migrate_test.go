package sqlite

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

func TestMigrateUpgradesPreStage2QuotaPolicySchemaIdempotently(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "pre_stage2.sqlite")
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	t.Cleanup(func() { _ = raw.Close() })

	// Seed gateway_api_key_identities and pre-Stage-2 gateway_quota_policies
	// (without name and traffic_json), plus gateway_api_key_policy_bindings.
	if _, err := raw.Exec(`create table gateway_api_key_identities (
		id text primary key,
		revision integer not null,
		lifecycle text not null,
		created_at_ms integer not null,
		updated_at_ms integer not null
	)`); err != nil {
		t.Fatalf("seed gateway_api_key_identities: %v", err)
	}
	if _, err := raw.Exec(`create table gateway_quota_policies (
		id text not null primary key check(length(id) = 32 and id not glob '*[^0-9a-f]*'),
		revision integer not null check(typeof(revision) = 'integer' and revision >= 1),
		state text not null check(state in ('active', 'disabled')),
		enforcement text not null check(enforcement = 'observed'),
		action text not null check(action = 'notify'),
		created_at_ms integer not null check(typeof(created_at_ms) = 'integer' and created_at_ms > 0),
		updated_at_ms integer not null check(typeof(updated_at_ms) = 'integer' and updated_at_ms >= created_at_ms)
	)`); err != nil {
		t.Fatalf("seed pre-stage2 table: %v", err)
	}
	if _, err := raw.Exec(`create table gateway_api_key_policy_bindings (
		api_key_id text not null primary key,
		policy_id text not null,
		revision integer not null,
		enabled integer not null,
		created_at_ms integer not null,
		updated_at_ms integer not null
	)`); err != nil {
		t.Fatalf("seed gateway_api_key_policy_bindings: %v", err)
	}
	// Seed gateway_quota_decision_events_v2 and a legacy pre-policy_id
	// gateway_quota_notification_dedupe table to verify evidence-based recovery:
	//   1) Key 1 notified under Policy A then rebound to Policy B -> unambiguous
	//      decision event proves Policy A (MUST NOT be misattributed to current Policy B).
	//   2) Key 2 has ambiguous decision events across Policy A and Policy B for
	//      the same (rule_id, policy_revision, window_start_ms) -> preserved as ''.
	//   3) Key 3 has no matching decision event -> preserved as ''.
	if _, err := raw.Exec(`create table gateway_quota_decision_events_v2 (
		decision_id text not null primary key,
		schema_version integer not null,
		dedupe_key text not null unique,
		api_key_id text not null,
		policy_id text not null,
		rule_id text not null,
		policy_revision integer not null,
		binding_revision integer not null,
		metric text not null,
		enforcement text not null,
		action text not null,
		outcome text not null,
		reason_code text not null,
		limit_value integer not null,
		observed_value integer,
		window_start_ms integer,
		window_end_ms integer,
		source_usage_event_id integer not null,
		source_event_fingerprint text not null,
		evidence_timestamp_ms integer not null,
		evaluated_at_ms integer not null
	)`); err != nil {
		t.Fatalf("seed gateway_quota_decision_events_v2: %v", err)
	}
	if _, err := raw.Exec(`create table gateway_quota_notification_dedupe (
		api_key_id text not null check(typeof(api_key_id) = 'text' and length(api_key_id) = 32 and api_key_id not glob '*[^0-9a-f]*'),
		rule_id text not null check(typeof(rule_id) = 'text' and length(rule_id) = 32 and rule_id not glob '*[^0-9a-f]*'),
		window_start_ms integer not null check(typeof(window_start_ms) = 'integer' and window_start_ms > 0),
		policy_revision integer not null check(typeof(policy_revision) = 'integer' and policy_revision >= 1),
		notified_at_ms integer not null check(typeof(notified_at_ms) = 'integer' and notified_at_ms > 0),
		primary key(api_key_id, rule_id, window_start_ms, policy_revision)
	)`); err != nil {
		t.Fatalf("seed pre-policy_id dedupe table: %v", err)
	}
	keyReboundID := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	keyAmbiguousID := "cccccccccccccccccccccccccccccccc"
	keyUnmatchedID := "dddddddddddddddddddddddddddddddd"
	legacyRuleID := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	policyAID := "0123456789abcdef0123456789abcdef"
	policyBID := "fedcba9876543210fedcba9876543210"
	if _, err := raw.Exec(`insert into gateway_api_key_identities (id, revision, lifecycle, created_at_ms, updated_at_ms)
		values (?, 1, 'active', 1000, 1000), (?, 1, 'active', 1000, 1000), (?, 1, 'active', 1000, 1000)`,
		keyReboundID, keyAmbiguousID, keyUnmatchedID); err != nil {
		t.Fatalf("seed key identities: %v", err)
	}
	if _, err := raw.Exec(`insert into gateway_quota_policies
		(id, revision, state, enforcement, action, created_at_ms, updated_at_ms)
		values (?, 1, 'active', 'observed', 'notify', 1000, 1000), (?, 1, 'active', 'observed', 'notify', 1000, 1000)`,
		policyAID, policyBID); err != nil {
		t.Fatalf("seed pre-stage2 policies: %v", err)
	}
	// Key 1 is NOW bound to Policy B even though its historical notification came from Policy A!
	if _, err := raw.Exec(`insert into gateway_api_key_policy_bindings
		(api_key_id, policy_id, revision, enabled, created_at_ms, updated_at_ms)
		values (?, ?, 2, 1, 1000, 2000), (?, ?, 1, 1, 1000, 1000)`,
		keyReboundID, policyBID, keyUnmatchedID, policyBID); err != nil {
		t.Fatalf("seed bindings: %v", err)
	}
	// Decision evidence: Key 1 uniquely matched Policy A; Key 2 ambiguously matched both A and B; Key 3 has none.
	if _, err := raw.Exec(`insert into gateway_quota_decision_events_v2
		(decision_id, schema_version, dedupe_key, api_key_id, policy_id, rule_id, policy_revision, binding_revision, metric, enforcement, action, outcome, reason_code, limit_value, observed_value, window_start_ms, window_end_ms, source_usage_event_id, source_event_fingerprint, evidence_timestamp_ms, evaluated_at_ms)
		values
		('00000000000000000000000000000001', 2, '0000000000000000000000000000000000000000000000000000000000000001', ?, ?, ?, 1, 1, 'request', 'observed', 'notify', 'notify_required', 'limit_reached', 1, 1, 1000, 5000, 1, '0000000000000000000000000000000000000000000000000000000000000001', 1500, 1500),
		('00000000000000000000000000000002', 2, '0000000000000000000000000000000000000000000000000000000000000002', ?, ?, ?, 1, 1, 'request', 'observed', 'notify', 'notify_required', 'limit_reached', 1, 1, 1000, 5000, 2, '0000000000000000000000000000000000000000000000000000000000000002', 1600, 1600),
		('00000000000000000000000000000003', 2, '0000000000000000000000000000000000000000000000000000000000000003', ?, ?, ?, 1, 2, 'request', 'observed', 'notify', 'notify_required', 'limit_reached', 1, 1, 1000, 5000, 3, '0000000000000000000000000000000000000000000000000000000000000003', 1650, 1650)`,
		keyReboundID, policyAID, legacyRuleID,
		keyAmbiguousID, policyAID, legacyRuleID,
		keyAmbiguousID, policyBID, legacyRuleID); err != nil {
		t.Fatalf("seed v2 decision evidence: %v", err)
	}
	if _, err := raw.Exec(`insert into gateway_quota_notification_dedupe
		(api_key_id, rule_id, window_start_ms, policy_revision, notified_at_ms)
		values (?, ?, 1000, 1, 1500), (?, ?, 1000, 1, 1600), (?, ?, 1000, 1, 1700)`,
		keyReboundID, legacyRuleID, keyAmbiguousID, legacyRuleID, keyUnmatchedID, legacyRuleID); err != nil {
		t.Fatalf("seed pre-policy_id dedupe rows: %v", err)
	}
	if err := Migrate(raw); err != nil {
		t.Fatalf("first Migrate: %v", err)
	}
	if err := Migrate(raw); err != nil {
		t.Fatalf("second Migrate (idempotency): %v", err)
	}

	var name, trafficJSON string
	if err := raw.QueryRow(`select name, traffic_json from gateway_quota_policies where id = ?`, policyAID).Scan(&name, &trafficJSON); err != nil {
		t.Fatalf("select upgraded columns: %v", err)
	}
	if name != "" || trafficJSON != "" {
		t.Fatalf("defaulted columns = (%q, %q), want empty", name, trafficJSON)
	}
	for _, tc := range []struct {
		label        string
		keyID        string
		wantPolicyID string
		wantNotified int64
	}{
		{"unambiguous decision evidence overrides current rebound policy", keyReboundID, policyAID, 1500},
		{"ambiguous 2-policy evidence stays unresolved", keyAmbiguousID, "", 1600},
		{"unmatched row stays unresolved even when key has current binding", keyUnmatchedID, "", 1700},
	} {
		var gotPolicyID, gotStatus string
		var gotWindowEnd, gotDeliveredAt, gotPrevEnd int64
		if err := raw.QueryRow(`select policy_id, window_end_ms, status, delivered_at_ms, prev_window_end_ms
			from gateway_quota_notification_dedupe
			where api_key_id = ? and rule_id = ? and window_start_ms = 1000 and policy_revision = 1`,
			tc.keyID, legacyRuleID).Scan(&gotPolicyID, &gotWindowEnd, &gotStatus, &gotDeliveredAt, &gotPrevEnd); err != nil {
			t.Fatalf("%s: select upgraded row: %v", tc.label, err)
		}
		if gotPolicyID != tc.wantPolicyID || gotWindowEnd != 0 || gotStatus != "delivered" || gotDeliveredAt != tc.wantNotified || gotPrevEnd != 0 {
			t.Fatalf("%s: got (%q, %d, %q, %d, %d), want (%q, 0, delivered, %d, 0)",
				tc.label, gotPolicyID, gotWindowEnd, gotStatus, gotDeliveredAt, gotPrevEnd, tc.wantPolicyID, tc.wantNotified)
		}
	}

	for _, table := range []string{
		"gateway_quota_policy_rules",
		"gateway_quota_policy_rules_v2",
		"gateway_quota_policy_retired_rule_ids",
		"gateway_quota_decision_events_v1",
		"gateway_quota_decision_events_v2",
		"gateway_quota_notification_dedupe",
		"gateway_api_key_policy_binding_generations",
	} {
		var exists int
		if err := raw.QueryRow(`select count(*) from sqlite_master where type='table' and name=?`, table).Scan(&exists); err != nil || exists != 1 {
			t.Fatalf("table %s missing after migrate: exists=%d err=%v", table, exists, err)
		}
	}
}

// TestStage1ToStage2ToStage1ReaderToStage2Compatibility verifies a SQLite
// schema/fixture simulation with an inline mock Stage 1 reader (P2-04), NOT a
// real Stage 1 binary runtime downgrade acceptance test:
//  1. Stage 1 DB fixture with v1 policy + binding + v1 decision upgrades cleanly to Stage 2.
//  2. Stage 2 writes a v2 multi-window + traffic policy and a traffic-only
//     policy, appends a v2 decision event, and records a delivered notification dedupe row.
//  3. Under the inline mock Stage 1 reader (simulating Stage 1 query/validation
//     assumptions against the upgraded SQLite file), DB integrity/FKs remain
//     clean and Stage 1 v1 records stay intact, while Stage 2 v2 policies fail
//     Stage 1 validation (zero rows in gateway_quota_policy_rules) and Stage 2
//     traffic_json/v2 tables remain unreadable to Stage 1.
//  4. Re-upgrading / rolling forward to Stage 2 preserves every v1 and v2 policy,
//     rule, traffic limit, decision, and notification dedupe row losslessly.
//
// Downgrade policy boundary: in-place downgrade from Stage 2 to Stage 1 is NOT
// supported once Stage 2-only policies exist (DeletePolicy also rejects deleting
// policies with historical GatewayDecision rows with 409 to preserve immutable
// audit history; unbinding alone leaves v2 policies unreadable by Stage 1
// readers). Supported recovery paths when Stage 2-only policies or decisions
// exist are pre-upgrade backup restore (with an explicit post-upgrade data-loss
// boundary) or rolling forward / re-upgrading to Stage 2.
func TestStage1ToStage2ToStage1ReaderToStage2Compatibility(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "stage1_stage2_compat.sqlite")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	// Step 1: Seed genuine Stage 1 schema (without Stage 2 columns/tables) and v1 data.
	stage1KeyID := "11111111111111111111111111111111"
	stage2MultiKeyID := "22222222222222222222222222222222"
	stage2TrafficKeyID := "33333333333333333333333333333333"
	v1PolicyID := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	v2MultiPolicyID := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	v2TrafficPolicyID := "cccccccccccccccccccccccccccccccc"
	v2Rule5h := "dddddddddddddddddddddddddddddddd"
	v2Rule24h := "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	v1DecisionID := "10101010101010101010101010101010"
	v2DecisionID := "20202020202020202020202020202020"
	v1Dedupe := "1111111111111111111111111111111111111111111111111111111111111111"
	v2Dedupe := "2222222222222222222222222222222222222222222222222222222222222222"

	for _, stmt := range []string{
		`create table gateway_api_key_identities (
			id text primary key,
			revision integer not null,
			lifecycle text not null,
			created_at_ms integer not null,
			updated_at_ms integer not null
		)`,
		`create table gateway_quota_policies (
			id text not null primary key check(length(id) = 32 and id not glob '*[^0-9a-f]*'),
			revision integer not null check(typeof(revision) = 'integer' and revision >= 1),
			state text not null check(state in ('active', 'disabled')),
			enforcement text not null check(enforcement = 'observed'),
			action text not null check(action = 'notify'),
			created_at_ms integer not null check(typeof(created_at_ms) = 'integer' and created_at_ms > 0),
			updated_at_ms integer not null check(typeof(updated_at_ms) = 'integer' and updated_at_ms >= created_at_ms)
		)`,
		`create table gateway_quota_policy_rules (
			policy_id text not null,
			metric text not null,
			limit_value integer not null,
			window_kind text not null,
			duration_ms integer,
			calendar_months integer,
			anchor_at_ms integer,
			timezone text not null default '',
			primary key(policy_id, metric),
			foreign key(policy_id) references gateway_quota_policies(id) on delete cascade
		)`,
		`create table gateway_api_key_policy_bindings (
			api_key_id text not null primary key,
			policy_id text not null,
			revision integer not null,
			enabled integer not null,
			created_at_ms integer not null,
			updated_at_ms integer not null,
			foreign key(api_key_id) references gateway_api_key_identities(id) on delete restrict,
			foreign key(policy_id) references gateway_quota_policies(id) on delete restrict
		)`,
		`create table gateway_quota_decision_events_v1 (
			decision_id text not null primary key,
			schema_version integer not null,
			dedupe_key text not null unique,
			api_key_id text not null,
			policy_id text not null,
			policy_revision integer not null,
			binding_revision integer not null,
			metric text not null,
			enforcement text not null,
			action text not null,
			outcome text not null,
			reason_code text not null,
			limit_value integer not null,
			observed_value integer,
			window_start_ms integer,
			window_end_ms integer,
			source_usage_event_id integer not null,
			source_event_fingerprint text not null,
			evidence_timestamp_ms integer not null,
			evaluated_at_ms integer not null
		)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed stage1 schema: %v", err)
		}
	}
	if _, err := db.Exec(`insert into gateway_api_key_identities (id, revision, lifecycle, created_at_ms, updated_at_ms)
		values (?, 1, 'active', 1000, 1000), (?, 1, 'active', 1000, 1000), (?, 1, 'active', 1000, 1000)`,
		stage1KeyID, stage2MultiKeyID, stage2TrafficKeyID); err != nil {
		t.Fatalf("seed stage1 keys: %v", err)
	}
	if _, err := db.Exec(`insert into gateway_quota_policies (id, revision, state, enforcement, action, created_at_ms, updated_at_ms)
		values (?, 1, 'active', 'observed', 'notify', 1000, 1000)`, v1PolicyID); err != nil {
		t.Fatalf("seed v1 policy: %v", err)
	}
	if _, err := db.Exec(`insert into gateway_quota_policy_rules (policy_id, metric, limit_value, window_kind, duration_ms, timezone)
		values (?, 'request', 100, 'rolling', 3600000, '')`, v1PolicyID); err != nil {
		t.Fatalf("seed v1 rule: %v", err)
	}
	if _, err := db.Exec(`insert into gateway_api_key_policy_bindings (api_key_id, policy_id, revision, enabled, created_at_ms, updated_at_ms)
		values (?, ?, 1, 1, 1000, 1000)`, stage1KeyID, v1PolicyID); err != nil {
		t.Fatalf("seed v1 binding: %v", err)
	}
	if _, err := db.Exec(`insert into gateway_quota_decision_events_v1
		(decision_id, schema_version, dedupe_key, api_key_id, policy_id, policy_revision, binding_revision, metric, enforcement, action, outcome, reason_code, limit_value, observed_value, window_start_ms, window_end_ms, source_usage_event_id, source_event_fingerprint, evidence_timestamp_ms, evaluated_at_ms)
		values (?, 1, ?, ?, ?, 1, 1, 'request', 'observed', 'notify', 'within_limit', 'within_limit', 100, 1, 1000, 3601000, 1, ?, 2000, 2100)`,
		v1DecisionID, v1Dedupe, stage1KeyID, v1PolicyID, v1Dedupe); err != nil {
		t.Fatalf("seed v1 decision: %v", err)
	}

	// Step 2: Upgrade Stage 1 DB -> Stage 2 and persist Stage 2 v2 multi-window + traffic-only policies.
	if err := Migrate(db); err != nil {
		t.Fatalf("Stage 1 -> Stage 2 Migrate: %v", err)
	}
	multiTrafficJSON := `{"rpm":60,"burst":10,"maxConcurrent":4,"maxRequestBodyBytes":1048576}`
	trafficOnlyJSON := `{"rpm":30,"maxConcurrent":2}`
	if _, err := db.Exec(`insert into gateway_quota_policies
		(id, name, revision, state, enforcement, action, traffic_json, created_at_ms, updated_at_ms)
		values (?, 'Multi Window Tier', 1, 'active', 'observed', 'notify', ?, 2000, 2000),
		       (?, 'Traffic Only Tier', 1, 'active', 'observed', 'notify', ?, 2000, 2000)`,
		v2MultiPolicyID, multiTrafficJSON, v2TrafficPolicyID, trafficOnlyJSON); err != nil {
		t.Fatalf("insert stage2 policies: %v", err)
	}
	if _, err := db.Exec(`insert into gateway_quota_policy_rules_v2
		(policy_id, rule_id, position, metric, limit_value, window_kind, duration_ms, timezone)
		values (?, ?, 0, 'request', 50, 'rolling', 18000000, ''),
		       (?, ?, 1, 'request', 500, 'rolling', 86400000, '')`,
		v2MultiPolicyID, v2Rule5h, v2MultiPolicyID, v2Rule24h); err != nil {
		t.Fatalf("insert stage2 v2 rules: %v", err)
	}
	if _, err := db.Exec(`insert into gateway_api_key_policy_bindings (api_key_id, policy_id, revision, enabled, created_at_ms, updated_at_ms)
		values (?, ?, 1, 1, 2000, 2000), (?, ?, 1, 1, 2000, 2000)`,
		stage2MultiKeyID, v2MultiPolicyID, stage2TrafficKeyID, v2TrafficPolicyID); err != nil {
		t.Fatalf("bind stage2 policies: %v", err)
	}
	if _, err := db.Exec(`insert into gateway_quota_decision_events_v2
		(decision_id, schema_version, dedupe_key, api_key_id, policy_id, rule_id, policy_revision, binding_revision, metric, enforcement, action, outcome, reason_code, limit_value, observed_value, window_start_ms, window_end_ms, source_usage_event_id, source_event_fingerprint, evidence_timestamp_ms, evaluated_at_ms)
		values (?, 2, ?, ?, ?, ?, 1, 1, 'request', 'observed', 'notify', 'notify_required', 'limit_reached', 50, 50, 1000, 18001000, 2, ?, 3000, 3100)`,
		v2DecisionID, v2Dedupe, stage2MultiKeyID, v2MultiPolicyID, v2Rule5h, v2Dedupe); err != nil {
		t.Fatalf("insert stage2 v2 decision: %v", err)
	}
	if _, err := db.Exec(`insert into gateway_quota_notification_dedupe
		(api_key_id, policy_id, rule_id, window_start_ms, window_end_ms, policy_revision, notified_at_ms, status, delivered_at_ms)
		values (?, ?, ?, 1000, 18001000, 1, 3100, 'delivered', 3100)`,
		stage2MultiKeyID, v2MultiPolicyID, v2Rule5h); err != nil {
		t.Fatalf("insert stage2 dedupe row: %v", err)
	}

	// Step 3: SQLite schema/fixture simulation using an inline mock Stage 1
	// reader/validator (stage1LoadAndValidatePolicy, modeling Stage 1 commit
	// 65bdc8910^ policystore.LoadPolicy + resourcepolicy.PolicySpec.Validate
	// requiring >= 1 rule in gateway_quota_policy_rules). This is NOT a real
	// Stage 1 binary runtime downgrade acceptance test:
	//   - Database integrity and foreign keys remain clean (zero corruption).
	//   - Stage 1 v1 policy, binding, and v1 decision read and validate intact.
	//   - Stage 2 v2 multi-window and traffic-only policies have 0 rows in
	//     gateway_quota_policy_rules, so the mock Stage 1 validator rejects them
	//     as invalid policies.
	//   - In-place downgrade from Stage 2 to Stage 1 is NOT supported once
	//     Stage 2-only policies exist: DeletePolicy rejects deleting policies
	//     with historical GatewayDecision rows with 409 to preserve immutable
	//     audit history, and unbinding alone leaves v2 policies unreadable by
	//     Stage 1 readers. Supported recovery paths are pre-upgrade backup
	//     restore (with explicit post-upgrade data-loss boundary) or rolling
	//     forward / re-upgrading to Stage 2.
	var integrity string
	if err := db.QueryRow(`pragma integrity_check`).Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("pragma integrity_check under Stage 1 reader = (%q, %v), want ok", integrity, err)
	}
	fkRows, err := db.Query(`pragma foreign_key_check`)
	if err != nil {
		t.Fatalf("pragma foreign_key_check: %v", err)
	}
	if fkRows.Next() {
		_ = fkRows.Close()
		t.Fatalf("foreign_key_check found violations after Stage 2 writes")
	}
	_ = fkRows.Close()

	errStage1EmptyRules := errors.New("stage1 invalid policy: zero rows in gateway_quota_policy_rules")
	// Inline mock Stage 1 reader simulating pre-Stage-2 policy loading/validation.
	stage1LoadAndValidatePolicy := func(policyID string) (int, error) {
		var id, state, enforcement, action string
		var rev, createdAt, updatedAt int64
		if err := db.QueryRow(`select id, revision, state, enforcement, action, created_at_ms, updated_at_ms
			from gateway_quota_policies where id = ?`, policyID).Scan(&id, &rev, &state, &enforcement, &action, &createdAt, &updatedAt); err != nil {
			return 0, err
		}
		var v1Rules int
		if err := db.QueryRow(`select count(*) from gateway_quota_policy_rules where policy_id = ?`, policyID).Scan(&v1Rules); err != nil {
			return 0, err
		}
		// Exact Stage 1 PolicySpec.Validate rule: len(Rules) == 0 -> ErrInvalidPolicy.
		if v1Rules == 0 {
			return 0, errStage1EmptyRules
		}
		return v1Rules, nil
	}
	if n, err := stage1LoadAndValidatePolicy(v1PolicyID); err != nil || n != 1 {
		t.Fatalf("Stage 1 reader on v1 policy = (%d, %v), want (1, nil)", n, err)
	}
	if n, err := stage1LoadAndValidatePolicy(v2MultiPolicyID); !errors.Is(err, errStage1EmptyRules) || n != 0 {
		t.Fatalf("Stage 1 reader on Stage 2 multi-window policy = (%d, %v), want (0, %v)", n, err, errStage1EmptyRules)
	}
	if n, err := stage1LoadAndValidatePolicy(v2TrafficPolicyID); !errors.Is(err, errStage1EmptyRules) || n != 0 {
		t.Fatalf("Stage 1 reader on Stage 2 traffic-only policy = (%d, %v), want (0, %v)", n, err, errStage1EmptyRules)
	}

	// Step 4: Re-upgrade back to Stage 2 -> verify exact persisted field values
	// (not just counts) across v1 + v2 policies, rules, bindings, decisions, and dedupe.
	if err := Migrate(db); err != nil {
		t.Fatalf("Re-upgrade to Stage 2 Migrate: %v", err)
	}
	// Verify v1 policy header + rule + binding + v1 decision exact values.
	var v1State, v1Enforcement, v1Action, v1Name, v1Traffic string
	var v1Rev, v1CreatedAt, v1UpdatedAt int64
	if err := db.QueryRow(`select revision, state, enforcement, action, name, traffic_json, created_at_ms, updated_at_ms
		from gateway_quota_policies where id = ?`, v1PolicyID).Scan(
		&v1Rev, &v1State, &v1Enforcement, &v1Action, &v1Name, &v1Traffic, &v1CreatedAt, &v1UpdatedAt); err != nil {
		t.Fatalf("read restored v1 policy: %v", err)
	}
	if v1Rev != 1 || v1State != "active" || v1Enforcement != "observed" || v1Action != "notify" ||
		v1Name != "" || v1Traffic != "" || v1CreatedAt != 1000 || v1UpdatedAt != 1000 {
		t.Fatalf("restored v1 policy mismatch: rev=%d state=%q enforcement=%q action=%q name=%q traffic=%q created=%d updated=%d",
			v1Rev, v1State, v1Enforcement, v1Action, v1Name, v1Traffic, v1CreatedAt, v1UpdatedAt)
	}
	var v1Metric, v1WindowKind string
	var v1Limit, v1Dur int64
	if err := db.QueryRow(`select metric, limit_value, window_kind, duration_ms from gateway_quota_policy_rules where policy_id = ?`, v1PolicyID).Scan(&v1Metric, &v1Limit, &v1WindowKind, &v1Dur); err != nil {
		t.Fatalf("read restored v1 rule: %v", err)
	}
	if v1Metric != "request" || v1Limit != 100 || v1WindowKind != "rolling" || v1Dur != 3600000 {
		t.Fatalf("restored v1 rule = (%q, %d, %q, %d), want (request, 100, rolling, 3600000)", v1Metric, v1Limit, v1WindowKind, v1Dur)
	}
	var v1DecKey, v1DecPol, v1DecOutcome string
	var v1DecObs, v1DecStart, v1DecEnd int64
	if err := db.QueryRow(`select api_key_id, policy_id, outcome, observed_value, window_start_ms, window_end_ms
		from gateway_quota_decision_events_v1 where decision_id = ?`, v1DecisionID).Scan(&v1DecKey, &v1DecPol, &v1DecOutcome, &v1DecObs, &v1DecStart, &v1DecEnd); err != nil {
		t.Fatalf("read restored v1 decision: %v", err)
	}
	if v1DecKey != stage1KeyID || v1DecPol != v1PolicyID || v1DecOutcome != "within_limit" || v1DecObs != 1 || v1DecStart != 1000 || v1DecEnd != 3601000 {
		t.Fatalf("restored v1 decision mismatch: (%q, %q, %q, %d, %d, %d)", v1DecKey, v1DecPol, v1DecOutcome, v1DecObs, v1DecStart, v1DecEnd)
	}
	// Verify all 3 bindings' exact (api_key_id -> policy_id, revision, enabled).
	for _, bwant := range []struct {
		keyID, policyID string
		rev, enabled    int
	}{
		{stage1KeyID, v1PolicyID, 1, 1},
		{stage2MultiKeyID, v2MultiPolicyID, 1, 1},
		{stage2TrafficKeyID, v2TrafficPolicyID, 1, 1},
	} {
		var gotPol string
		var gotRev, gotEnabled int
		if err := db.QueryRow(`select policy_id, revision, enabled from gateway_api_key_policy_bindings where api_key_id = ?`, bwant.keyID).Scan(&gotPol, &gotRev, &gotEnabled); err != nil {
			t.Fatalf("read restored binding for %s: %v", bwant.keyID, err)
		}
		if gotPol != bwant.policyID || gotRev != bwant.rev || gotEnabled != bwant.enabled {
			t.Fatalf("restored binding %s = (%q, %d, %d), want (%q, %d, %d)", bwant.keyID, gotPol, gotRev, gotEnabled, bwant.policyID, bwant.rev, bwant.enabled)
		}
	}
	// Verify Stage 2 v2 policies exact name + traffic_json.
	var restoredName, restoredTraffic string
	if err := db.QueryRow(`select name, traffic_json from gateway_quota_policies where id = ?`, v2MultiPolicyID).Scan(&restoredName, &restoredTraffic); err != nil {
		t.Fatalf("read restored v2 multi-window policy: %v", err)
	}
	if restoredName != "Multi Window Tier" || restoredTraffic != multiTrafficJSON {
		t.Fatalf("restored multi-window policy = (%q, %q), want ('Multi Window Tier', %q)", restoredName, restoredTraffic, multiTrafficJSON)
	}
	if err := db.QueryRow(`select name, traffic_json from gateway_quota_policies where id = ?`, v2TrafficPolicyID).Scan(&restoredName, &restoredTraffic); err != nil {
		t.Fatalf("read restored v2 traffic-only policy: %v", err)
	}
	if restoredName != "Traffic Only Tier" || restoredTraffic != trafficOnlyJSON {
		t.Fatalf("restored traffic-only policy = (%q, %q), want ('Traffic Only Tier', %q)", restoredName, restoredTraffic, trafficOnlyJSON)
	}
	// Verify exact v2 rules order, rule_id, limit_value, window_kind, duration_ms.
	rows, err := db.Query(`select rule_id, position, metric, limit_value, window_kind, duration_ms
		from gateway_quota_policy_rules_v2 where policy_id = ? order by position asc`, v2MultiPolicyID)
	if err != nil {
		t.Fatalf("query restored v2 rules: %v", err)
	}
	type ruleRow struct {
		id, metric, kind string
		pos              int
		limit, dur       int64
	}
	var gotRules []ruleRow
	for rows.Next() {
		var r ruleRow
		if err := rows.Scan(&r.id, &r.pos, &r.metric, &r.limit, &r.kind, &r.dur); err != nil {
			_ = rows.Close()
			t.Fatalf("scan restored v2 rule: %v", err)
		}
		gotRules = append(gotRules, r)
	}
	_ = rows.Close()
	wantRules := []ruleRow{
		{id: v2Rule5h, pos: 0, metric: "request", limit: 50, kind: "rolling", dur: 18000000},
		{id: v2Rule24h, pos: 1, metric: "request", limit: 500, kind: "rolling", dur: 86400000},
	}
	if len(gotRules) != len(wantRules) || gotRules[0] != wantRules[0] || gotRules[1] != wantRules[1] {
		t.Fatalf("restored v2 rules = %+v, want %+v", gotRules, wantRules)
	}
	// Verify exact v2 decision event coordinates.
	var v2DecKey, v2DecPol, v2DecRule, v2DecOutcome string
	var v2DecLimit, v2DecObs, v2DecStart, v2DecEnd int64
	if err := db.QueryRow(`select api_key_id, policy_id, rule_id, outcome, limit_value, observed_value, window_start_ms, window_end_ms
		from gateway_quota_decision_events_v2 where decision_id = ?`, v2DecisionID).Scan(
		&v2DecKey, &v2DecPol, &v2DecRule, &v2DecOutcome, &v2DecLimit, &v2DecObs, &v2DecStart, &v2DecEnd); err != nil {
		t.Fatalf("read restored v2 decision: %v", err)
	}
	if v2DecKey != stage2MultiKeyID || v2DecPol != v2MultiPolicyID || v2DecRule != v2Rule5h ||
		v2DecOutcome != "notify_required" || v2DecLimit != 50 || v2DecObs != 50 || v2DecStart != 1000 || v2DecEnd != 18001000 {
		t.Fatalf("restored v2 decision mismatch: (%q, %q, %q, %q, %d, %d, %d, %d)",
			v2DecKey, v2DecPol, v2DecRule, v2DecOutcome, v2DecLimit, v2DecObs, v2DecStart, v2DecEnd)
	}
	// Verify exact delivered notification dedupe row values.
	var dedupeStatus string
	var dedupeStart, dedupeEnd, dedupeDeliveredAt int64
	if err := db.QueryRow(`select window_start_ms, window_end_ms, status, delivered_at_ms
		from gateway_quota_notification_dedupe where api_key_id = ? and policy_id = ? and rule_id = ? and policy_revision = 1`,
		stage2MultiKeyID, v2MultiPolicyID, v2Rule5h).Scan(&dedupeStart, &dedupeEnd, &dedupeStatus, &dedupeDeliveredAt); err != nil {
		t.Fatalf("read restored dedupe row: %v", err)
	}
	if dedupeStart != 1000 || dedupeEnd != 18001000 || dedupeStatus != "delivered" || dedupeDeliveredAt != 3100 {
		t.Fatalf("restored dedupe row = (%d, %d, %q, %d), want (1000, 18001000, delivered, 3100)",
			dedupeStart, dedupeEnd, dedupeStatus, dedupeDeliveredAt)
	}
}
