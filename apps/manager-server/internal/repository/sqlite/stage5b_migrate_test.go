package sqlite

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestMigrateStage5BAddsScheduleAccessColumnIdempotently(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "stage5b_upgrade.sqlite")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer db.Close()

	// Seed a Stage 4 gateway_quota_policies table missing schedule_access_json.
	if _, err := db.Exec(`create table gateway_quota_policies (
		id text not null primary key check(length(id) = 32 and id not glob '*[^0-9a-f]*'),
		revision integer not null check(typeof(revision) = 'integer' and revision >= 1),
		state text not null check(state in ('active', 'disabled')),
		enforcement text not null check(enforcement = 'observed'),
		action text not null check(action = 'notify'),
		name text not null default '',
		traffic_json text not null default '',
		model_access_json text not null default '',
		ip_access_json text not null default '',
		endpoint_access_json text not null default '',
		created_at_ms integer not null check(typeof(created_at_ms) = 'integer' and created_at_ms > 0),
		updated_at_ms integer not null check(typeof(updated_at_ms) = 'integer' and updated_at_ms >= created_at_ms)
	)`); err != nil {
		t.Fatalf("seed legacy gateway_quota_policies: %v", err)
	}
	if _, err := db.Exec(`insert into gateway_quota_policies
		(id, revision, state, enforcement, action, name, created_at_ms, updated_at_ms)
		values ('11111111111111111111111111111111', 1, 'active', 'observed', 'notify', 'Legacy Policy', 1000, 1000)`); err != nil {
		t.Fatalf("seed legacy row: %v", err)
	}

	if err := Migrate(db); err != nil {
		t.Fatalf("first Migrate: %v", err)
	}
	cols := migrationTableColumns(t, db, "gateway_quota_policies")
	if !cols["schedule_access_json"] {
		t.Fatalf("schedule_access_json missing after Migrate: %+v", cols)
	}
	var sched string
	if err := db.QueryRow(`select schedule_access_json from gateway_quota_policies where id = '11111111111111111111111111111111'`).Scan(&sched); err != nil {
		t.Fatalf("read migrated row: %v", err)
	}
	if sched != "" {
		t.Fatalf("default schedule_access_json = %q, want empty", sched)
	}

	// Second Migrate must remain idempotent.
	if err := Migrate(db); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
}
