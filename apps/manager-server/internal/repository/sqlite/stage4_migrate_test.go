package sqlite

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

func assertStage4Constraints(t *testing.T, db *sql.DB, policyID, keyID string) {
	t.Helper()
	if _, err := db.Exec(`pragma foreign_keys = on`); err != nil {
		t.Fatalf("enable foreign_keys: %v", err)
	}

	// Valid Stage 4 soft request/token, lifetime, first_use, and model_selector rules succeed.
	validRules := []struct {
		name       string
		ruleID     string
		pos        int
		metric     string
		windowKind string
		durMS      any
		calMonths  any
		anchorMS   any
		tz         string
		modelSel   string
		enf        string
		act        string
		dur        string
	}{
		{"soft token lifetime model", "a0000000000000000000000000000001", 20, "token", "lifetime", nil, nil, nil, "", "gpt-4o", "soft", "reject", "none"},
		{"soft request first_use", "a0000000000000000000000000000002", 21, "request", "first_use", 86400000, nil, nil, "", "", "soft", "reject", "none"},
		{"hard request first_use calendar", "a0000000000000000000000000000003", 22, "request", "first_use", nil, 1, nil, "UTC", "claude-4-sonnet", "hard", "reject", "crash_durable"},
	}
	for _, tc := range validRules {
		if _, err := db.Exec(`insert into gateway_quota_policy_rules_v2
			(policy_id, rule_id, position, metric, limit_value, window_kind, duration_ms, calendar_months, anchor_at_ms, timezone, model_selector, enforcement, action, durability)
			values (?, ?, ?, ?, 100, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			policyID, tc.ruleID, tc.pos, tc.metric, tc.windowKind, tc.durMS, tc.calMonths, tc.anchorMS, tc.tz, tc.modelSel, tc.enf, tc.act, tc.dur); err != nil {
			t.Fatalf("insert valid stage4 rule %s: %v", tc.name, err)
		}
	}

	// Illegal Stage 4 combinations MUST fail SQLite CHECK constraints.
	if _, err := db.Exec(`insert into gateway_quota_policy_rules_v2
		(policy_id, rule_id, position, metric, limit_value, window_kind, duration_ms, timezone, enforcement, action, durability)
		values (?, 'b0000000000000000000000000000001', 30, 'cost', 100, 'rolling', 60000, '', 'soft', 'reject', 'none')`, policyID); err == nil {
		t.Fatal("SQLite accepted soft/cost rule")
	}
	if _, err := db.Exec(`insert into gateway_quota_policy_rules_v2
		(policy_id, rule_id, position, metric, limit_value, window_kind, duration_ms, timezone, enforcement, action, durability)
		values (?, 'b0000000000000000000000000000002', 31, 'token', 100, 'rolling', 60000, '', 'soft', 'reject', 'runtime_local')`, policyID); err == nil {
		t.Fatal("SQLite accepted soft/runtime_local rule")
	}
	if _, err := db.Exec(`insert into gateway_quota_policy_rules_v2
		(policy_id, rule_id, position, metric, limit_value, window_kind, duration_ms, timezone, enforcement, action, durability)
		values (?, 'b0000000000000000000000000000003', 32, 'token', 100, 'rolling', 60000, '', 'hard', 'reject', 'crash_durable')`, policyID); err == nil {
		t.Fatal("SQLite accepted hard/token rule")
	}
	if _, err := db.Exec(`insert into gateway_quota_policy_rules_v2
		(policy_id, rule_id, position, metric, limit_value, window_kind, duration_ms, timezone, enforcement, action, durability)
		values (?, 'b0000000000000000000000000000004', 33, 'token', 100, 'lifetime', 60000, '', 'soft', 'reject', 'none')`, policyID); err == nil {
		t.Fatal("SQLite accepted lifetime window with duration_ms")
	}
	if _, err := db.Exec(`insert into gateway_quota_policy_rules_v2
		(policy_id, rule_id, position, metric, limit_value, window_kind, duration_ms, anchor_at_ms, timezone, enforcement, action, durability)
		values (?, 'b0000000000000000000000000000005', 34, 'token', 100, 'first_use', 60000, 1700000000000, '', 'soft', 'reject', 'none')`, policyID); err == nil {
		t.Fatal("SQLite accepted first_use window with anchor_at_ms")
	}

	// Verify Stage 4 tables exist with gateway_ prefix.
	rows, err := db.Query(`select name from sqlite_master where type='table' and (name like 'gateway_%' or name like 'governance_%')`)
	if err != nil {
		t.Fatalf("query tables: %v", err)
	}
	tables := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan table name: %v", err)
		}
		if !strings.HasPrefix(name, "gateway_") && !strings.HasPrefix(name, "governance_") {
			t.Fatalf("unexpected non-prefixed table %q", name)
		}
		tables[name] = true
	}
	_ = rows.Close()
	for _, want := range []string{
		"gateway_global_governance_config",
		"gateway_quota_first_use_anchors",
		"gateway_shared_quota_pools",
		"gateway_shared_quota_pool_rules",
		"gateway_shared_quota_pool_retired_rule_ids",
		"gateway_shared_quota_pool_memberships",
		"gateway_shared_quota_pool_membership_history",
	} {
		if !tables[want] {
			t.Fatalf("missing Stage 4 table %q", want)
		}
	}

	// Verify shared pool and membership FK + CHECK constraints.
	if _, err := db.Exec(`insert into gateway_shared_quota_pools (id, name, revision, state, created_at_ms, updated_at_ms)
		values ('c0000000000000000000000000000001', 'Pool A', 1, 'active', 1000, 1000)`); err != nil {
		t.Fatalf("insert pool: %v", err)
	}
	if _, err := db.Exec(`insert into gateway_shared_quota_pool_rules
		(pool_id, rule_id, position, metric, limit_value, window_kind, duration_ms, timezone, model_selector, enforcement, action, durability)
		values ('c0000000000000000000000000000001', 'd0000000000000000000000000000001', 0, 'cost', 100, 'lifetime', null, '', '', 'soft', 'reject', 'none')`); err == nil {
		t.Fatal("pool accepted soft/cost rule")
	}
	if _, err := db.Exec(`insert into gateway_shared_quota_pool_rules
		(pool_id, rule_id, position, metric, limit_value, window_kind, duration_ms, timezone, model_selector, enforcement, action, durability)
		values ('c0000000000000000000000000000001', 'd0000000000000000000000000000003', 0, 'request', 100, 'lifetime', null, '', '', 'observed', 'notify', 'none')`); err == nil {
		t.Fatal("pool accepted observed/notify rule")
	}
	if _, err := db.Exec(`insert into gateway_shared_quota_pool_rules
		(pool_id, rule_id, position, metric, limit_value, window_kind, duration_ms, timezone, model_selector, enforcement, action, durability)
		values ('c0000000000000000000000000000001', 'd0000000000000000000000000000002', 0, 'token', 1000, 'lifetime', null, '', 'gpt-4o', 'soft', 'reject', 'none')`); err != nil {
		t.Fatalf("insert valid pool rule: %v", err)
	}
	if _, err := db.Exec(`insert into gateway_shared_quota_pool_memberships (pool_id, api_key_id, created_at_ms)
		values ('c0000000000000000000000000000001', ?, 1000)`, keyID); err != nil {
		t.Fatalf("insert pool membership: %v", err)
	}
	// Verify migration backfills open pool membership history rows for pre-existing active memberships.
	if _, err := db.Exec(`delete from gateway_shared_quota_pool_membership_history where pool_id = 'c0000000000000000000000000000001'`); err != nil {
		t.Fatalf("clear pool membership history: %v", err)
	}
	if err := Migrate(db); err != nil {
		t.Fatalf("re-migrate for pool membership history backfill: %v", err)
	}
	var backfilledCount int
	if err := db.QueryRow(`select count(*) from gateway_shared_quota_pool_membership_history
		where pool_id = 'c0000000000000000000000000000001' and api_key_id = ? and joined_at_ms = 1000 and left_at_ms is null`, keyID).Scan(&backfilledCount); err != nil {
		t.Fatalf("query backfilled history: %v", err)
	}
	if backfilledCount != 1 {
		t.Fatalf("backfilled history rows = %d, want 1", backfilledCount)
	}

	// Clean up inserted test rows for idempotent re-verification.
	_, _ = db.Exec(`delete from gateway_shared_quota_pool_membership_history where pool_id = 'c0000000000000000000000000000001'`)
	_, _ = db.Exec(`delete from gateway_shared_quota_pool_memberships where pool_id = 'c0000000000000000000000000000001'`)
	_, _ = db.Exec(`delete from gateway_shared_quota_pool_rules where pool_id = 'c0000000000000000000000000000001'`)
	_, _ = db.Exec(`delete from gateway_shared_quota_pools where id = 'c0000000000000000000000000000001'`)
	_, _ = db.Exec(`delete from gateway_quota_policy_rules_v2 where policy_id = ? and rule_id like 'a000000000000000000000000000000%'`, policyID)
}

func TestMigrateStage4FromStage3SchemaIsIdempotent(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "stage3.db")
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	defer rawDB.Close()

	// Seed a Stage 3 schema before Stage 4 columns/CHECK/tables exist.
	stage3DDL := []string{
		`create table gateway_api_key_identities (
			id text not null primary key,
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
			name text not null default '',
			traffic_json text not null default '',
			model_access_json text not null default '',
			created_at_ms integer not null check(typeof(created_at_ms) = 'integer' and created_at_ms > 0),
			updated_at_ms integer not null check(typeof(updated_at_ms) = 'integer' and updated_at_ms >= created_at_ms)
		)`,
		`create table gateway_quota_policy_rules_v2 (
			policy_id text not null check(typeof(policy_id) = 'text' and length(policy_id) = 32 and policy_id not glob '*[^0-9a-f]*'),
			rule_id text not null check(typeof(rule_id) = 'text' and length(rule_id) = 32 and rule_id not glob '*[^0-9a-f]*'),
			position integer not null default 0 check(typeof(position) = 'integer' and position >= 0),
			metric text not null check(metric in ('request', 'token', 'cost')),
			limit_value integer not null check(typeof(limit_value) = 'integer' and limit_value > 0),
			window_kind text not null check(window_kind in ('rolling', 'fixed')),
			duration_ms integer check(duration_ms is null or typeof(duration_ms) = 'integer'),
			calendar_months integer check(calendar_months is null or typeof(calendar_months) = 'integer'),
			anchor_at_ms integer check(anchor_at_ms is null or typeof(anchor_at_ms) = 'integer'),
			timezone text not null default '',
			enforcement text not null default 'observed' check(enforcement in ('observed', 'hard')),
			action text not null default 'notify' check(action in ('notify', 'reject')),
			durability text not null default 'none' check(durability in ('none', 'runtime_local', 'crash_durable')),
			primary key(policy_id, rule_id),
			foreign key(policy_id) references gateway_quota_policies(id) on delete restrict,
			check(
				(window_kind = 'rolling' and coalesce(duration_ms, 0) > 0 and calendar_months is null and anchor_at_ms is null and timezone = '')
				or (window_kind = 'fixed' and coalesce(duration_ms, 0) > 0 and calendar_months is null and coalesce(anchor_at_ms, 0) > 0 and timezone = '')
				or (window_kind = 'fixed' and duration_ms is null and coalesce(calendar_months, 0) > 0 and coalesce(anchor_at_ms, 0) > 0 and length(timezone) > 0)
			),
			check(
				(enforcement = 'observed' and action = 'notify' and durability = 'none')
				or (enforcement = 'hard' and metric = 'request' and action = 'reject' and durability in ('runtime_local', 'crash_durable'))
			)
		)`,
		`create index idx_stage3_rules_v2_pos on gateway_quota_policy_rules_v2(policy_id, position)`,
		`insert into gateway_api_key_identities (id, revision, lifecycle, created_at_ms, updated_at_ms)
			values ('11111111111111111111111111111111', 1, 'active', 1000, 1000)`,
		`insert into gateway_quota_policies (id, revision, state, enforcement, action, name, traffic_json, model_access_json, created_at_ms, updated_at_ms)
			values ('aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 3, 'active', 'observed', 'notify', 'Stage3 Plan', '{"rpm":60}', '{"mode":"allowlist","models":["gpt-4o"]}', 1000, 2000)`,
		`insert into gateway_quota_policy_rules_v2 (policy_id, rule_id, position, metric, limit_value, window_kind, duration_ms, timezone, enforcement, action, durability)
			values ('aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb', 1, 'request', 500, 'rolling', 3600000, '', 'hard', 'reject', 'runtime_local')`,
	}
	for _, stmt := range stage3DDL {
		if _, err := rawDB.Exec(stmt); err != nil {
			t.Fatalf("seed stage3 schema: %v", err)
		}
	}
	_ = rawDB.Close()

	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open(stage3.db): %v", err)
	}
	defer db.Close()

	verify := func(pass string) {
		t.Helper()
		var ipJSON, epJSON string
		if err := db.QueryRow(`select ip_access_json, endpoint_access_json from gateway_quota_policies where id = 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'`).Scan(&ipJSON, &epJSON); err != nil {
			t.Fatalf("%s: scan ip/endpoint json: %v", pass, err)
		}
		if ipJSON != "" || epJSON != "" {
			t.Fatalf("%s: expected empty defaults, got (%q, %q)", pass, ipJSON, epJSON)
		}

		var modelSel, enf, dur string
		if err := db.QueryRow(`select model_selector, enforcement, durability from gateway_quota_policy_rules_v2 where rule_id = 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb'`).Scan(&modelSel, &enf, &dur); err != nil {
			t.Fatalf("%s: scan existing rule: %v", pass, err)
		}
		if modelSel != "" || enf != "hard" || dur != "runtime_local" {
			t.Fatalf("%s: preserved rule = (%q, %q, %q)", pass, modelSel, enf, dur)
		}

		var idxCount int
		if err := db.QueryRow(`select count(*) from sqlite_master where type='index' and tbl_name='gateway_quota_policy_rules_v2' and name='idx_stage3_rules_v2_pos'`).Scan(&idxCount); err != nil || idxCount != 1 {
			t.Fatalf("%s: secondary index missing: count=%d err=%v", pass, idxCount, err)
		}
		assertStage4Constraints(t, db, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "11111111111111111111111111111111")
	}

	verify("first Migrate")
	if err := Migrate(db); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
	verify("second idempotent Migrate")
}

func TestMigrateAddsClosedByRevocationColumnToExistingHistoryTable(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "pre_closed_by_rev.db")
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	defer rawDB.Close()

	for _, stmt := range []string{
		`create table gateway_api_key_identities (
			id text primary key,
			revision integer not null,
			lifecycle text not null,
			created_at_ms integer not null,
			updated_at_ms integer not null
		)`,
		`create table gateway_shared_quota_pools (
			id text primary key,
			name text not null,
			revision integer not null,
			state text not null,
			created_at_ms integer not null,
			updated_at_ms integer not null
		)`,
		`create table gateway_shared_quota_pool_membership_history (
			id integer primary key autoincrement,
			pool_id text not null,
			api_key_id text not null,
			joined_at_ms integer not null,
			left_at_ms integer
		)`,
	} {
		if _, err := rawDB.Exec(stmt); err != nil {
			t.Fatalf("seed legacy table: %v", err)
		}
	}
	_ = rawDB.Close()

	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open(pre_closed_by_rev.db): %v", err)
	}
	defer db.Close()

	var colCount int
	if err := db.QueryRow(`select count(*) from pragma_table_info('gateway_shared_quota_pool_membership_history') where name = 'closed_by_revocation'`).Scan(&colCount); err != nil {
		t.Fatalf("inspect pragma_table_info: %v", err)
	}
	if colCount != 1 {
		t.Fatalf("closed_by_revocation column count = %d, want 1", colCount)
	}
}
