package labs

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	labsrepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/labs"
	sqliterepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/security"
)

func proxyServiceFixture(t *testing.T) (*ProxyDirectory, *sql.DB, *security.Protector) {
	t.Helper()
	db, err := sqliterepo.Open(filepath.Join(t.TempDir(), "manager.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	protector, err := security.NewProtector([]byte("fixture-data-key"))
	if err != nil {
		t.Fatal(err)
	}
	svc := NewProxyDirectory(labsrepo.NewProxyDirectory(db), protector)
	var id int
	svc.newID = func() (string, error) {
		id++
		return fmt.Sprintf("%032x", id), nil
	}
	svc.now = func() time.Time { return time.UnixMilli(1700000000000) }
	return svc, db, protector
}

func proxyInput(rawURL string) ProxyItemInput {
	return ProxyItemInput{Name: "test", ProxyURL: rawURL, Enabled: true, Tags: []string{"edge"}, Note: "fixture", FallbackGroup: "backups"}
}

func createProxy(t *testing.T, svc *ProxyDirectory, rawURL string) string {
	t.Helper()
	view, err := svc.Create(t.Context(), 0, proxyInput(rawURL))
	if err != nil || len(view.Items) != 1 || view.Revision != 1 {
		t.Fatalf("create: %+v %v", view, err)
	}
	return view.Items[0].ID
}

func readProxyRow(t *testing.T, db *sql.DB) string {
	t.Helper()
	var raw string
	if err := db.QueryRowContext(t.Context(), `select value from settings where key=?`, labsrepo.ProxyDirectoryKey).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestProxyDirectoryCredentialLifecycle(t *testing.T) {
	svc, db, protector := proxyServiceFixture(t)
	ctx := t.Context()
	const (
		secret   = "pass-fixture%40value"
		original = "https://fixture-user:" + secret + "@proxy.example:8443"
	)
	id := createProxy(t, svc, original)
	raw := readProxyRow(t, db)
	if strings.Contains(raw, "fixture-user") || strings.Contains(raw, "pass-fixture") || !strings.Contains(raw, "enc:v1:") {
		t.Fatal("directory persisted an unsealed credential")
	}
	view, err := svc.List(ctx)
	encoded, _ := json.Marshal(view)
	if err != nil || view.Items[0].DisplayURL != "https://proxy.example:8443" || !view.Items[0].HasCredentials || view.Items[0].GlobalCompatible ||
		strings.Contains(string(encoded), "fixture-user") || strings.Contains(string(encoded), "pass-fixture") || strings.Contains(string(encoded), "enc:v1:") {
		t.Fatal("list projection did not redact credentials")
	}
	if value, err := NewProxyDirectory(labsrepo.NewProxyDirectory(db), protector).Resolve(ctx, id); err != nil || value != original {
		t.Fatalf("resolve persisted credential: %v", err)
	}
	for _, changed := range []string{"http://proxy.example:8443", "https://other.example:8443", "https://proxy.example:9443"} {
		if _, err := svc.Replace(ctx, id, 1, proxyInput(changed)); !errors.Is(err, ErrInvalidProxyItem) {
			t.Fatalf("implicit redirect to changed endpoint was not rejected: %v", err)
		}
	}
	originalItem, _ := svc.repo.Get(ctx)
	// Uppercase DNS names and leading-zero ports compare as the same canonical endpoint.
	if _, err := svc.Replace(ctx, id, 1, proxyInput("https://PROXY.EXAMPLE:08443")); err != nil {
		t.Fatal(err)
	}
	retained, _ := svc.repo.Get(ctx)
	if originalItem.Items[0].CredentialEnvelope != retained.Items[0].CredentialEnvelope {
		t.Fatal("retention rewrote the credential envelope")
	}
	const replacement = "socks5://new-user:changed-fixture-password@other.example:1080"
	if _, err := svc.Replace(ctx, id, 2, proxyInput(replacement)); err != nil {
		t.Fatalf("explicit replacement: %v", err)
	}
	if value, err := svc.Resolve(ctx, id); err != nil || value != replacement {
		t.Fatalf("explicit replacement did not resolve: %v", err)
	}
	clear := proxyInput("http://clear.example:8888")
	clear.ClearCredentials = true
	clear.Enabled = false
	view, err = svc.Replace(ctx, id, 3, clear)
	if err != nil || view.Items[0].HasCredentials || !view.Items[0].GlobalCompatible || strings.Contains(readProxyRow(t, db), "enc:v1:") {
		t.Fatal("explicit clearing did not remove ciphertext")
	}
	if _, err := svc.Resolve(ctx, id); !errors.Is(err, ErrProxyItemDisabled) {
		t.Fatalf("disabled item resolved: %v", err)
	}
	if _, err := svc.Test(ctx, id); !errors.Is(err, ErrProxyItemDisabled) {
		t.Fatalf("disabled item probed: %v", err)
	}
	if _, err := svc.Delete(ctx, id, 4); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Resolve(ctx, id); !errors.Is(err, ErrProxyItemNotFound) {
		t.Fatalf("deleted item resolved: %v", err)
	}
}

func TestProxyCredentialsFailClosedWithNilWrongAndMalformedProtectors(t *testing.T) {
	const original = "https://fixture-user:original-secret@proxy.example:8443"
	const replacement = "https://updated-user:replacement-secret@proxy.example:8443"
	for _, scenario := range []string{"nil", "uninitialized", "wrong-key", "non-envelope", "foreign-envelope", "changed-endpoint"} {
		t.Run(scenario, func(t *testing.T) {
			svc, db, protector := proxyServiceFixture(t)
			id := createProxy(t, svc, original)
			ctx := t.Context()
			endpoint := "https://proxy.example:8443"
			switch scenario {
			case "nil":
				svc.protector = nil
			case "uninitialized":
				svc.protector = new(security.Protector)
			case "wrong-key":
				svc.protector, _ = security.NewProtector([]byte("wrong-data-key"))
			default:
				record, err := svc.repo.Get(ctx)
				if err != nil {
					t.Fatal(err)
				}
				switch scenario {
				case "non-envelope":
					record.Items[0].CredentialEnvelope = "enc:v1:legacy-cleartext-secret"
				case "foreign-envelope":
					record.Items[0].CredentialEnvelope, _ = protector.ProtectString(credentialPrefix(strings.Repeat("a", 32)) + original)
				case "changed-endpoint":
					record.Items[0].Host = "changed.example"
					endpoint = "https://changed.example:8443"
				}
				raw, _ := json.Marshal(record)
				if _, err := db.ExecContext(ctx, `update settings set value=? where key=?`, string(raw), labsrepo.ProxyDirectoryKey); err != nil {
					t.Fatal(err)
				}
			}
			before := readProxyRow(t, db)
			if view, err := svc.List(ctx); err != nil || len(view.Items) != 1 || !view.Items[0].HasCredentials || view.Items[0].DisplayURL != endpoint {
				t.Fatal("list must work without opening stored credentials")
			}
			assertClosed := func(err error) {
				t.Helper()
				if !errors.Is(err, ErrProxyCredentialsUnavailable) || strings.Contains(err.Error(), "secret") {
					t.Fatalf("not a sanitized credential error: %v", err)
				}
			}
			_, err := svc.Resolve(ctx, id)
			assertClosed(err)
			_, err = svc.Test(ctx, id) // No socket or DNS request on a failed open.
			assertClosed(err)
			_, err = svc.Replace(ctx, id, 1, proxyInput(endpoint))
			assertClosed(err)
			_, err = svc.Replace(ctx, id, 1, proxyInput(replacement))
			assertClosed(err)
			if readProxyRow(t, db) != before {
				t.Fatal("failed operation mutated persisted credentials")
			}
			clear := proxyInput("http://other.example:8080")
			clear.ClearCredentials = true
			if _, err = svc.Replace(ctx, id, 1, clear); err != nil {
				t.Fatalf("explicit clear must recover unusable credentials: %v", err)
			}
		})
	}
	svc, _, _ := proxyServiceFixture(t)
	svc.protector = nil
	if _, err := svc.Create(t.Context(), 0, proxyInput(original)); !errors.Is(err, ErrProxyCredentialsUnavailable) {
		t.Fatalf("nil protector accepted authenticated create: %v", err)
	}
	id := createProxy(t, svc, "http://proxy.example:8080")
	if _, err := svc.Replace(t.Context(), id, 1, proxyInput(replacement)); !errors.Is(err, ErrProxyCredentialsUnavailable) {
		t.Fatalf("nil protector accepted credential replacement: %v", err)
	}
}

func TestProxyDirectoryStrictURLsAndLimits(t *testing.T) {
	for _, raw := range []string{
		"direct", "ftp://proxy.example:80", "http:proxy.example:80", "https://proxy.example", "http://proxy.example:+80",
		"http://proxy.example:0", "http://proxy.example:65536", "http://proxy.example:80/", "http://proxy.example:80?", "http://proxy.example:80#",
		"http://proxy.example:80\\other.example", "http://[proxy.example]:80", "http://[fe80::1%25eth0]:80", "http://127.1:80", "http://foo..example:80",
		"http://u:password-sentinel@evil@proxy.example:80", "http://u:password-sentinel%0a@proxy.example:80", "http://u:password-sentinel%20@proxy.example:80",
		"http://u@proxy.example:80", "http://u:@proxy.example:80", "http://:p@proxy.example:80", " http://proxy.example:80", "http://u:" + strings.Repeat("p", 256) + "@proxy.example:80",
	} {
		if _, _, err := parseProxyURL(raw); !errors.Is(err, ErrInvalidProxyItem) || strings.Contains(err.Error(), "password-sentinel") {
			t.Fatalf("malformed URL was not rejected safely: %v", err)
		}
	}
	for _, raw := range []string{"http://example.com:8080", "https://proxy.example:443", "socks5://[2001:db8::1]:1080", "socks5h://u:p%40q@proxy.example:1080"} {
		if e, _, err := parseProxyURL(raw); err != nil || !e.valid() {
			t.Fatalf("expected valid endpoint: %s %v", raw, err)
		}
	}
	svc, _, _ := proxyServiceFixture(t)
	for _, edit := range []func(*ProxyItemInput){
		func(in *ProxyItemInput) { in.Name = strings.Repeat("n", maxProxyNameBytes+1) },
		func(in *ProxyItemInput) { in.Tags = make([]string, maxProxyTags+1) },
		func(in *ProxyItemInput) { in.Tags = []string{strings.Repeat("f", maxProxyTagBytes+1)} },
		func(in *ProxyItemInput) { in.Note = strings.Repeat("x", maxProxyNoteBytes+1) },
		func(in *ProxyItemInput) { in.Note = "http://u:private-pass@proxy.example:80" },
		func(in *ProxyItemInput) { in.Note = "private-pass" },
		func(in *ProxyItemInput) { in.Note = "pasted password: private-pass" },
		func(in *ProxyItemInput) { in.FallbackGroup = strings.Repeat("x", maxProxyGroupBytes+1) },
	} {
		in := proxyInput("http://u:private-pass@proxy.example:80")
		edit(&in)
		if _, err := svc.Create(t.Context(), 0, in); !errors.Is(err, ErrInvalidProxyItem) || strings.Contains(err.Error(), "private-pass") {
			t.Fatalf("expected redacted metadata error, got %v", err)
		}
	}
	if _, err := svc.repo.Update(t.Context(), 0, func(items []labsrepo.ProxyRecord) ([]labsrepo.ProxyRecord, error) {
		for i := range labsrepo.MaxProxyDirectoryItems {
			items = append(items, labsrepo.ProxyRecord{ID: fmt.Sprintf("%032x", i), Name: "full", Scheme: "http", Host: "proxy.example", Port: 8080})
		}
		return items, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create(t.Context(), 1, proxyInput("http://proxy.example:8080")); !errors.Is(err, ErrProxyDirectoryFull) {
		t.Fatalf("expected capacity error, got %v", err)
	}
}
