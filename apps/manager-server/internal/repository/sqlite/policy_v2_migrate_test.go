package sqlite

import (
	"database/sql"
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

	// Create a pre-Stage-2 gateway_quota_policies table (without name and traffic_json)
	// and insert an existing v1 policy row to confirm upgrade preserves it cleanly.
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
	// Also seed a pre-window_end_ms gateway_quota_notification_dedupe table to
	// verify idempotent column addition preserves existing rows.
	if _, err := raw.Exec(`create table gateway_quota_notification_dedupe (
		api_key_id text not null check(typeof(api_key_id) = 'text' and length(api_key_id) = 32 and api_key_id not glob '*[^0-9a-f]*'),
		rule_id text not null check(typeof(rule_id) = 'text' and length(rule_id) = 32 and rule_id not glob '*[^0-9a-f]*'),
		window_start_ms integer not null check(typeof(window_start_ms) = 'integer' and window_start_ms > 0),
		policy_revision integer not null check(typeof(policy_revision) = 'integer' and policy_revision >= 1),
		notified_at_ms integer not null check(typeof(notified_at_ms) = 'integer' and notified_at_ms > 0),
		primary key(api_key_id, rule_id, window_start_ms, policy_revision)
	)`); err != nil {
		t.Fatalf("seed pre-window_end_ms dedupe table: %v", err)
	}
	legacyKeyID := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	legacyRuleID := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	if _, err := raw.Exec(`insert into gateway_quota_notification_dedupe
		(api_key_id, rule_id, window_start_ms, policy_revision, notified_at_ms)
		values (?, ?, 1000, 1, 1500)`, legacyKeyID, legacyRuleID); err != nil {
		t.Fatalf("seed pre-window_end_ms dedupe row: %v", err)
	}
	legacyID := "0123456789abcdef0123456789abcdef"
	if _, err := raw.Exec(`insert into gateway_quota_policies
		(id, revision, state, enforcement, action, created_at_ms, updated_at_ms)
		values (?, 1, 'active', 'observed', 'notify', 1000, 1000)`, legacyID); err != nil {
		t.Fatalf("seed pre-stage2 row: %v", err)
	}
	if err := Migrate(raw); err != nil {
		t.Fatalf("first Migrate: %v", err)
	}
	if err := Migrate(raw); err != nil {
		t.Fatalf("second Migrate (idempotency): %v", err)
	}

	var name, trafficJSON string
	if err := raw.QueryRow(`select name, traffic_json from gateway_quota_policies where id = ?`, legacyID).Scan(&name, &trafficJSON); err != nil {
		t.Fatalf("select upgraded columns: %v", err)
	}
	if name != "" || trafficJSON != "" {
		t.Fatalf("defaulted columns = (%q, %q), want empty", name, trafficJSON)
	}
	var dedupeWindowEnd int64
	if err := raw.QueryRow(`select window_end_ms from gateway_quota_notification_dedupe
		where api_key_id = ? and rule_id = ? and window_start_ms = 1000 and policy_revision = 1`,
		legacyKeyID, legacyRuleID).Scan(&dedupeWindowEnd); err != nil {
		t.Fatalf("select upgraded window_end_ms: %v", err)
	}
	if dedupeWindowEnd != 0 {
		t.Fatalf("defaulted window_end_ms = %d, want 0", dedupeWindowEnd)
	}

	for _, table := range []string{
		"gateway_quota_policy_rules",
		"gateway_quota_policy_rules_v2",
		"gateway_quota_policy_retired_rule_ids",
		"gateway_quota_decision_events_v1",
		"gateway_quota_decision_events_v2",
		"gateway_quota_notification_dedupe",
	} {
		var exists int
		if err := raw.QueryRow(`select count(*) from sqlite_master where type='table' and name=?`, table).Scan(&exists); err != nil || exists != 1 {
			t.Fatalf("table %s missing after migrate: exists=%d err=%v", table, exists, err)
		}
	}
}
