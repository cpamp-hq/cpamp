package sqlite

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
)

func assertStage3FC01Constraints(t *testing.T, db *sql.DB, policyID string) {
	t.Helper()

	// Ensure foreign key enforcement is active on the test database.
	if _, err := db.Exec(`pragma foreign_keys = on`); err != nil {
		t.Fatalf("enable foreign_keys: %v", err)
	}

	// Valid hard request rules (runtime_local and crash_durable) and valid observed rules succeed.
	validRules := []struct {
		name       string
		ruleID     string
		pos        int
		metric     string
		windowKind string
		durationMS any
		anchorMS   any
		enf        string
		act        string
		dur        string
	}{
		{"observed token", "90000000000000000000000000000001", 10, "token", "rolling", 60000, nil, "observed", "notify", "none"},
		{"hard runtime_local rolling", "90000000000000000000000000000002", 11, "request", "rolling", 60000, nil, "hard", "reject", "runtime_local"},
		{"hard crash_durable fixed", "90000000000000000000000000000003", 12, "request", "fixed", 86400000, 1700000000000, "hard", "reject", "crash_durable"},
	}
	for _, tc := range validRules {
		if _, err := db.Exec(`insert into gateway_quota_policy_rules_v2
			(policy_id, rule_id, position, metric, limit_value, window_kind, duration_ms, anchor_at_ms, timezone, enforcement, action, durability)
			values (?, ?, ?, ?, 100, ?, ?, ?, '', ?, ?, ?)`,
			policyID, tc.ruleID, tc.pos, tc.metric, tc.windowKind, tc.durationMS, tc.anchorMS, tc.enf, tc.act, tc.dur); err != nil {
			t.Fatalf("insert valid rule %s: %v", tc.name, err)
		}
	}

	// Full FC-01 illegal-combination negative matrix MUST be rejected by SQLite compound CHECK constraints.
	illegalCases := []struct {
		name   string
		metric string
		enf    string
		act    string
		dur    string
	}{
		{"hard/reject/token/runtime_local", "token", "hard", "reject", "runtime_local"},
		{"hard/reject/token/crash_durable", "token", "hard", "reject", "crash_durable"},
		{"hard/reject/cost/runtime_local", "cost", "hard", "reject", "runtime_local"},
		{"hard/reject/cost/crash_durable", "cost", "hard", "reject", "crash_durable"},
		{"hard/notify/request/runtime_local", "request", "hard", "notify", "runtime_local"},
		{"hard/notify/request/crash_durable", "request", "hard", "notify", "crash_durable"},
		{"hard/reject/request/none", "request", "hard", "reject", "none"},
		{"hard/notify/token/none", "token", "hard", "notify", "none"},
		{"observed/reject/request/none", "request", "observed", "reject", "none"},
		{"observed/reject/token/none", "token", "observed", "reject", "none"},
		{"observed/notify/request/runtime_local", "request", "observed", "notify", "runtime_local"},
		{"observed/notify/request/crash_durable", "request", "observed", "notify", "crash_durable"},
		{"observed/notify/cost/runtime_local", "cost", "observed", "notify", "runtime_local"},
	}
	for i, tc := range illegalCases {
		ruleID := fmt.Sprintf("8000000000000000000000000000%04x", i+1)
		_, err := db.Exec(`insert into gateway_quota_policy_rules_v2
			(policy_id, rule_id, position, metric, limit_value, window_kind, duration_ms, timezone, enforcement, action, durability)
			values (?, ?, ?, ?, 100, 'rolling', 60000, '', ?, ?, ?)`,
			policyID, ruleID, 100+i, tc.metric, tc.enf, tc.act, tc.dur)
		if err == nil {
			t.Fatalf("SQLite accepted illegal FC-01 combo %s", tc.name)
		}
	}

	// Foreign key to gateway_quota_policies must be enforced.
	if _, err := db.Exec(`insert into gateway_quota_policy_rules_v2
		(policy_id, rule_id, position, metric, limit_value, window_kind, duration_ms, timezone, enforcement, action, durability)
		values ('ffffffffffffffffffffffffffffffff', '70000000000000000000000000000001', 0, 'request', 100, 'rolling', 60000, '', 'observed', 'notify', 'none')`); err == nil {
		t.Fatal("SQLite accepted rule referencing missing gateway_quota_policies row")
	}

	// restore_epoch < 1 rejected by CHECK constraint.
	if _, err := db.Exec(`insert or replace into governance_policy_state (id, revision, restore_epoch, updated_at_ms) values (1, 1, 0, 1000)`); err == nil {
		t.Fatal("SQLite accepted restore_epoch = 0")
	}

	// Clean up inserted test rows so repeated assertions after a second Migrate() stay clean.
	if _, err := db.Exec(`delete from gateway_quota_policy_rules_v2 where policy_id = ? and rule_id like '9000000000000000000000000000000%'`, policyID); err != nil {
		t.Fatalf("cleanup valid test rules: %v", err)
	}
}

func TestMigrateStage3UpgradeFromStage2SchemaIsIdempotent(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "stage2.db")
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	defer rawDB.Close()

	// Seed a Stage 2 database missing Stage 3 columns and compound FC-01 CHECK:
	// - gateway_quota_policies without model_access_json
	// - gateway_quota_policy_rules_v2 without enforcement/action/durability (plus custom secondary index)
	// - governance_policy_state without restore_epoch
	stage2DDL := []string{
		`create table gateway_quota_policies (
			id text primary key not null check(typeof(id) = 'text' and length(id) = 32 and id not glob '*[^0-9a-f]*'),
			revision integer not null check(typeof(revision) = 'integer' and revision >= 1),
			state text not null check(state in ('active', 'disabled')),
			enforcement text not null check(enforcement = 'observed'),
			action text not null check(action = 'notify'),
			name text not null default '',
			traffic_json text not null default '',
			created_at_ms integer not null check(typeof(created_at_ms) = 'integer' and created_at_ms > 0),
			updated_at_ms integer not null check(typeof(updated_at_ms) = 'integer' and updated_at_ms >= created_at_ms)
		)`,
		`create table gateway_quota_policy_rules_v2 (
			policy_id text not null,
			rule_id text not null,
			position integer not null default 0,
			metric text not null check(metric in ('request', 'token', 'cost')),
			limit_value integer not null,
			window_kind text not null check(window_kind in ('rolling', 'fixed')),
			duration_ms integer,
			calendar_months integer,
			anchor_at_ms integer,
			timezone text not null default '',
			primary key(policy_id, rule_id)
		)`,
		`create index idx_stage2_custom_rules_v2_pos on gateway_quota_policy_rules_v2(policy_id, position)`,
		`create table governance_policy_state (
			id integer primary key check(id = 1),
			revision integer not null default 1 check(typeof(revision) = 'integer' and revision >= 1),
			updated_at_ms integer not null default 0 check(typeof(updated_at_ms) = 'integer' and updated_at_ms >= 0)
		)`,
		`insert into gateway_quota_policies (id, revision, state, enforcement, action, name, traffic_json, created_at_ms, updated_at_ms)
			values ('aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 2, 'active', 'observed', 'notify', 'Stage2 Plan', '', 1000, 2000)`,
		`insert into gateway_quota_policy_rules_v2 (policy_id, rule_id, position, metric, limit_value, window_kind, duration_ms, timezone)
			values ('aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb', 3, 'request', 500, 'rolling', 3600000, '')`,
		`insert into governance_policy_state (id, revision, updated_at_ms) values (1, 7, 2000)`,
	}
	for _, stmt := range stage2DDL {
		if _, err := rawDB.Exec(stmt); err != nil {
			t.Fatalf("seed stage2 schema: %v", err)
		}
	}
	if err := rawDB.Close(); err != nil {
		t.Fatalf("close seed db: %v", err)
	}

	// Open runs Migrate once; verify upgraded defaults, preserved data/index, and compound FC-01 CHECK.
	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open(stage2.db): %v", err)
	}
	defer db.Close()

	verifyUpgraded := func(pass string) {
		t.Helper()
		var modelAccessJSON string
		if err := db.QueryRow(`select model_access_json from gateway_quota_policies where id = 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'`).Scan(&modelAccessJSON); err != nil {
			t.Fatalf("%s: query upgraded model_access_json: %v", pass, err)
		}
		if modelAccessJSON != "" {
			t.Fatalf("%s: upgraded model_access_json = %q, want empty", pass, modelAccessJSON)
		}

		var pos int
		var limit int64
		var enf, act, dur string
		if err := db.QueryRow(`select position, limit_value, enforcement, action, durability from gateway_quota_policy_rules_v2 where rule_id = 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb'`).
			Scan(&pos, &limit, &enf, &act, &dur); err != nil {
			t.Fatalf("%s: query upgraded v2 rule: %v", pass, err)
		}
		if pos != 3 || limit != 500 || enf != "observed" || act != "notify" || dur != "none" {
			t.Fatalf("%s: upgraded v2 rule = (pos=%d, limit=%d, %q, %q, %q), want (3, 500, observed, notify, none)", pass, pos, limit, enf, act, dur)
		}

		var idxCount int
		if err := db.QueryRow(`select count(*) from sqlite_master where type='index' and tbl_name='gateway_quota_policy_rules_v2' and name='idx_stage2_custom_rules_v2_pos'`).Scan(&idxCount); err != nil || idxCount != 1 {
			t.Fatalf("%s: custom secondary index missing after rebuild: count=%d err=%v", pass, idxCount, err)
		}

		var revision, restoreEpoch int64
		if err := db.QueryRow(`select revision, restore_epoch from governance_policy_state where id = 1`).Scan(&revision, &restoreEpoch); err != nil {
			t.Fatalf("%s: query upgraded governance_policy_state: %v", pass, err)
		}
		if revision != 7 || restoreEpoch != 1 {
			t.Fatalf("%s: upgraded governance_policy_state = (revision=%d, restore_epoch=%d), want (7, 1)", pass, revision, restoreEpoch)
		}

		assertStage3FC01Constraints(t, db, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	}

	verifyUpgraded("after first Migrate")
	if err := Migrate(db); err != nil {
		t.Fatalf("second Migrate(stage2.db): %v", err)
	}
	verifyUpgraded("after second idempotent Migrate")
}

func TestMigrateStage3UpgradeFromPreStage2AndPartialAlterSchemasEnforceFC01(t *testing.T) {
	t.Run("pre_stage2_upgrade", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "pre_stage2.db")
		rawDB, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatalf("open raw sqlite: %v", err)
		}
		for _, stmt := range []string{
			`create table gateway_quota_policies (
				id text not null primary key check(length(id) = 32 and id not glob '*[^0-9a-f]*'),
				revision integer not null check(typeof(revision) = 'integer' and revision >= 1),
				state text not null check(state in ('active', 'disabled')),
				enforcement text not null check(enforcement = 'observed'),
				action text not null check(action = 'notify'),
				created_at_ms integer not null check(typeof(created_at_ms) = 'integer' and created_at_ms > 0),
				updated_at_ms integer not null check(typeof(updated_at_ms) = 'integer' and updated_at_ms >= created_at_ms)
			)`,
			`insert into gateway_quota_policies (id, revision, state, enforcement, action, created_at_ms, updated_at_ms)
				values ('cccccccccccccccccccccccccccccccc', 1, 'active', 'observed', 'notify', 1000, 1000)`,
		} {
			if _, err := rawDB.Exec(stmt); err != nil {
				t.Fatalf("seed pre-stage2 schema: %v", err)
			}
		}
		if err := rawDB.Close(); err != nil {
			t.Fatalf("close pre-stage2 db: %v", err)
		}

		db, err := Open(dbPath)
		if err != nil {
			t.Fatalf("Open(pre_stage2.db): %v", err)
		}
		defer db.Close()
		assertStage3FC01Constraints(t, db, "cccccccccccccccccccccccccccccccc")
		if err := Migrate(db); err != nil {
			t.Fatalf("second Migrate(pre_stage2.db): %v", err)
		}
		assertStage3FC01Constraints(t, db, "cccccccccccccccccccccccccccccccc")
	})

	t.Run("partial_single_column_alter_upgrade_preserves_observed_and_hard_rows", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "partial_alter_stage3.db")
		rawDB, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatalf("open raw sqlite: %v", err)
		}
		for _, stmt := range []string{
			`create table gateway_quota_policies (
				id text primary key not null check(typeof(id) = 'text' and length(id) = 32 and id not glob '*[^0-9a-f]*'),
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
			// Simulate a table upgraded by bare ALTER TABLE ADD COLUMN: individual column checks exist,
			// but the compound FC-01 CHECK constraint is missing.
			`create table gateway_quota_policy_rules_v2 (
				policy_id text not null,
				rule_id text not null,
				position integer not null default 0,
				metric text not null check(metric in ('request', 'token', 'cost')),
				limit_value integer not null,
				window_kind text not null check(window_kind in ('rolling', 'fixed')),
				duration_ms integer,
				calendar_months integer,
				anchor_at_ms integer,
				timezone text not null default '',
				enforcement text not null default 'observed' check(enforcement in ('observed', 'hard')),
				action text not null default 'notify' check(action in ('notify', 'reject')),
				durability text not null default 'none' check(durability in ('none', 'runtime_local', 'crash_durable')),
				primary key(policy_id, rule_id)
			)`,
			`insert into gateway_quota_policies (id, revision, state, enforcement, action, name, traffic_json, model_access_json, created_at_ms, updated_at_ms)
				values ('dddddddddddddddddddddddddddddddd', 1, 'active', 'observed', 'notify', 'Partial', '', '', 1000, 1000)`,
			`insert into gateway_quota_policy_rules_v2 (policy_id, rule_id, position, metric, limit_value, window_kind, duration_ms, timezone, enforcement, action, durability)
				values
				('dddddddddddddddddddddddddddddddd', 'e0000000000000000000000000000001', 0, 'token', 10000, 'rolling', 60000, '', 'observed', 'notify', 'none'),
				('dddddddddddddddddddddddddddddddd', 'e0000000000000000000000000000002', 1, 'request', 250, 'rolling', 60000, '', 'hard', 'reject', 'runtime_local')`,
		} {
			if _, err := rawDB.Exec(stmt); err != nil {
				t.Fatalf("seed partial-alter schema: %v", err)
			}
		}
		if err := rawDB.Close(); err != nil {
			t.Fatalf("close partial-alter db: %v", err)
		}

		db, err := Open(dbPath)
		if err != nil {
			t.Fatalf("Open(partial_alter_stage3.db): %v", err)
		}
		defer db.Close()

		// Verify both pre-existing valid observed and hard rows were preserved verbatim.
		var enf1, act1, dur1, enf2, act2, dur2 string
		if err := db.QueryRow(`select enforcement, action, durability from gateway_quota_policy_rules_v2 where rule_id = 'e0000000000000000000000000000001'`).Scan(&enf1, &act1, &dur1); err != nil {
			t.Fatalf("select observed row: %v", err)
		}
		if err := db.QueryRow(`select enforcement, action, durability from gateway_quota_policy_rules_v2 where rule_id = 'e0000000000000000000000000000002'`).Scan(&enf2, &act2, &dur2); err != nil {
			t.Fatalf("select hard row: %v", err)
		}
		if enf1 != "observed" || act1 != "notify" || dur1 != "none" || enf2 != "hard" || act2 != "reject" || dur2 != "runtime_local" {
			t.Fatalf("preserved rows mismatch: row1=(%s,%s,%s) row2=(%s,%s,%s)", enf1, act1, dur1, enf2, act2, dur2)
		}

		assertStage3FC01Constraints(t, db, "dddddddddddddddddddddddddddddddd")
		if err := Migrate(db); err != nil {
			t.Fatalf("second Migrate(partial_alter_stage3.db): %v", err)
		}
		assertStage3FC01Constraints(t, db, "dddddddddddddddddddddddddddddddd")
	})
}

func TestPolicyStage3FreshSchemaCheckConstraints(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "fresh_stage3.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	if _, err := db.Exec(`insert into gateway_quota_policies (id, revision, state, enforcement, action, name, traffic_json, model_access_json, created_at_ms, updated_at_ms)
		values ('11111111111111111111111111111111', 1, 'active', 'observed', 'notify', 'P', '', '', 1000, 1000)`); err != nil {
		t.Fatalf("seed policy: %v", err)
	}

	assertStage3FC01Constraints(t, db, "11111111111111111111111111111111")
	if err := Migrate(db); err != nil {
		t.Fatalf("second Migrate(fresh_stage3.db): %v", err)
	}
	assertStage3FC01Constraints(t, db, "11111111111111111111111111111111")
}
