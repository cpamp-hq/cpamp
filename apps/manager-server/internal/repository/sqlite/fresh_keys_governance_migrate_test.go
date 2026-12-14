package sqlite

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestFreshKeysGovernanceMigrationIdempotent(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy-governance.db")
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	// Simulate an older database where fresh_client_api_keys exists without
	// paused or expires_at_ms columns and without governance_policy_state.
	setupStmts := []string{
		`create table gateway_api_key_identities (
			id text primary key,
			revision integer not null,
			lifecycle text not null,
			created_at_ms integer not null,
			updated_at_ms integer not null
		)`,
		`create table fresh_client_api_keys (
			request_id text primary key,
			api_key_id text not null unique references gateway_api_key_identities(id),
			secret_ciphertext text not null,
			secret_hash text not null unique,
			masked_preview text not null,
			name text not null default '',
			name_revision integer not null default 1 check(typeof(name_revision) = 'integer' and name_revision >= 1),
			origin text not null default 'workspace' check(origin in ('workspace','installer','adopted'))
		)`,
		`create table fresh_client_api_key_secret_history (
			secret_hash text primary key,
			api_key_id text not null references gateway_api_key_identities(id),
			secret_ciphertext text not null,
			masked_preview text not null,
			origin text not null,
			retired_at_ms integer not null
		)`,
		`insert into gateway_api_key_identities(id, revision, lifecycle, created_at_ms, updated_at_ms)
			values('0123456789abcdef0123456789abcdef', 1, 'active', 1700000000000, 1700000000000)`,
		`insert into fresh_client_api_keys(request_id, api_key_id, secret_ciphertext, secret_hash, masked_preview, name, name_revision, origin)
			values('req-legacy-1', '0123456789abcdef0123456789abcdef', 'enc:v1:stub', 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 'cpamp_sk_…1234', 'Legacy Key', 1, 'workspace')`,
	}
	for _, stmt := range setupStmts {
		if _, err := rawDB.Exec(stmt); err != nil {
			t.Fatalf("seed legacy schema: %v", err)
		}
	}

	// Run migration twice to verify idempotency.
	if err := ensureFreshKeyColumns(rawDB); err != nil {
		t.Fatalf("first ensureFreshKeyColumns: %v", err)
	}
	if err := ensureFreshKeyColumns(rawDB); err != nil {
		t.Fatalf("second ensureFreshKeyColumns: %v", err)
	}

	var paused int
	var expiresAtMS int64
	if err := rawDB.QueryRow(`select paused, expires_at_ms from fresh_client_api_keys where request_id = 'req-legacy-1'`).Scan(&paused, &expiresAtMS); err != nil {
		t.Fatalf("query migrated row: %v", err)
	}
	if paused != 0 || expiresAtMS != 0 {
		t.Fatalf("migrated defaults = (paused=%d, expires_at_ms=%d), want (0, 0)", paused, expiresAtMS)
	}

	var tableName string
	if err := rawDB.QueryRow(`select name from sqlite_master where type = 'table' and name = 'governance_policy_state'`).Scan(&tableName); err != nil {
		t.Fatalf("query governance_policy_state table: %v", err)
	}
	if tableName != "governance_policy_state" {
		t.Fatalf("tableName = %q, want governance_policy_state", tableName)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
}
