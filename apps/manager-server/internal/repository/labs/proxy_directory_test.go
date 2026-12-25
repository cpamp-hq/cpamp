package labs

import (
	"errors"
	"strings"
	"testing"
)

const repoProxyID = "0123456789abcdef0123456789abcdef"

func TestProxyDirectoryIsolationAndCAS(t *testing.T) {
	db, _ := openTestSQLite(t)
	ctx := t.Context()
	for _, key := range []string{"manager_config_v1", "labs.feature.proxy_directory.v1"} {
		if _, err := db.ExecContext(ctx, `insert into settings(key,value,updated_at_ms) values(?, 'untouched', 42)`, key); err != nil {
			t.Fatal(err)
		}
	}
	repo := NewProxyDirectory(db)
	initial, err := repo.Get(ctx)
	if err != nil || initial.Revision != 0 || initial.Items == nil || len(initial.Items) != 0 {
		t.Fatalf("unexpected initial directory: %+v, %v", initial, err)
	}

	// Force two writers to build their mutation from the same empty snapshot.
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	results := make(chan error, 2)
	for _, writer := range []*ProxyDirectory{repo, NewProxyDirectory(db)} {
		go func() {
			_, err := writer.Update(ctx, 0, func(items []ProxyRecord) ([]ProxyRecord, error) {
				entered <- struct{}{}
				<-release
				return append(items, ProxyRecord{ID: repoProxyID, Name: "test", Scheme: "http", Host: "example.com", Port: 8080}), nil
			})
			results <- err
		}()
	}
	<-entered
	<-entered
	close(release)
	successes, conflicts := 0, 0
	for range 2 {
		err := <-results
		var conflict *RevisionConflictError
		switch {
		case err == nil:
			successes++
		case errors.As(err, &conflict) && conflict.Expected == 0 && conflict.Actual == 1:
			conflicts++
		default:
			t.Fatalf("unexpected writer result: %v", err)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("successes=%d conflicts=%d", successes, conflicts)
	}

	if _, err := repo.Update(ctx, 0, func([]ProxyRecord) ([]ProxyRecord, error) {
		t.Fatal("stale mutation ran")
		return nil, nil
	}); !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("stale result: %v", err)
	}
	if _, err := repo.Update(ctx, 1, func(items []ProxyRecord) ([]ProxyRecord, error) {
		items[0].CredentialEnvelope = "plaintext-password-never-save"
		return items, nil
	}); !errors.Is(err, errProxyDirectoryStorage) || strings.Contains(err.Error(), "plaintext-password-never-save") {
		t.Fatalf("expected sanitized envelope write rejection, got %v", err)
	}
	reloaded, err := NewProxyDirectory(db).Get(ctx)
	if err != nil || reloaded.Revision != 1 || len(reloaded.Items) != 1 || reloaded.Items[0].CredentialEnvelope != "" {
		t.Fatalf("write rejection changed the document: %+v, %v", reloaded, err)
	}
	for _, key := range []string{"manager_config_v1", "labs.feature.proxy_directory.v1"} {
		var value string
		var timestamp int64
		if err := db.QueryRowContext(ctx, `select value,updated_at_ms from settings where key=?`, key).Scan(&value, &timestamp); err != nil || value != "untouched" || timestamp != 42 {
			t.Fatalf("unrelated setting %q modified: %v", key, err)
		}
	}
}

func TestProxyDirectoryRejectsInvalidAndOversizedDocuments(t *testing.T) {
	db, _ := openTestSQLite(t)
	repo := NewProxyDirectory(db)
	for _, raw := range []string{
		`{"schema_version":2,"revision":1,"items":[]}`,
		`{"schema_version":1,"revision":0,"items":[]}`,
		`{"schema_version":1,"revision":1,"items":null}`,
		`{"schema_version":1,"revision":1,"items":[]} {}`,
		`{"schema_version":1,"revision":1,"items":[],"unexpected":"raw-secret-sentinel"}`,
		strings.Repeat("x", maxProxyDirectoryBytes+1),
	} {
		if _, err := db.ExecContext(t.Context(), `insert into settings(key,value,updated_at_ms) values(?,?,1) on conflict(key) do update set value=excluded.value`, ProxyDirectoryKey, raw); err != nil {
			t.Fatal(err)
		}
		if _, err := repo.Get(t.Context()); !errors.Is(err, errProxyDirectoryStorage) || strings.Contains(err.Error(), "raw-secret-sentinel") {
			t.Fatalf("expected sanitized decode rejection, got %v", err)
		}
	}
}
