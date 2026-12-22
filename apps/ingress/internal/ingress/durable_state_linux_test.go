//go:build linux

package ingress

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLinuxDurableStateExecuteOnlyAncestorTraversal(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("execute-only 0111 directory permission test requires non-root euid")
	}

	now := time.UnixMilli(1_700_000_000_000)
	base := t.TempDir()
	// Emulate Full Docker / Linux multi-UID /data (01771 root:cpamp-manager) where
	// cpamp-ingress has traverse (--x) permission on the parent without read permission,
	// while owning the 0700 ingress-state leaf directory.
	ancestor := filepath.Join(base, "data-exec-only")
	leaf := filepath.Join(ancestor, "ingress-state")
	if err := os.MkdirAll(leaf, 0o700); err != nil {
		t.Fatalf("mkdirAll %s: %v", leaf, err)
	}
	if err := os.Chmod(leaf, 0o700); err != nil {
		t.Fatalf("chmod leaf 0700: %v", err)
	}
	if err := os.Chmod(ancestor, 0o111); err != nil {
		t.Fatalf("chmod ancestor 0111: %v", err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(ancestor, 0o700)
	})

	// Confirm the ancestor truly denies O_RDONLY readdir for this process.
	if _, err := os.ReadDir(ancestor); err == nil {
		t.Fatalf("expected ReadDir(%q) to fail on 0111 ancestor directory", ancestor)
	}

	const secret = "sk-linux-exec-only-ancestor"
	store1 := NewPolicyStore(
		nil,
		WithDurableStateDir(leaf),
		WithPolicyClock(func() time.Time { return now }),
		WithPolicyFailClosedOnUnknown(true),
	)
	if diag := store1.Diagnostics(); !diag.DurableStateHealthy || diag.DurableInitFailed || diag.DurableMetaFailed {
		_ = store1.Close()
		t.Fatalf("expected healthy durable state under 0111 ancestor, got %+v", diag)
	}
	if err := store1.Apply(makeUnixDurableDirSnap(secret, 2, now)); err != nil {
		_ = store1.Close()
		t.Fatalf("store1.Apply: %v", err)
	}

	for i := range 2 {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		if dec := store1.EvaluateRequest(req); !dec.Allowed {
			_ = store1.Close()
			t.Fatalf("request %d under 0111 ancestor denied unexpectedly: %+v", i+1, dec)
		}
	}
	req3 := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	req3.Header.Set("Authorization", "Bearer "+secret)
	if dec := store1.EvaluateRequest(req3); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests {
		_ = store1.Close()
		t.Fatalf("request 3 = %+v, want 429 quota_exceeded", dec)
	}
	if err := store1.Close(); err != nil {
		t.Fatalf("store1.Close: %v", err)
	}

	// Reopen a fresh store against the same 0111 ancestor and confirm the durable
	// quota ledger persisted and still enforces 429 across restarts.
	store2 := NewPolicyStore(
		nil,
		WithDurableStateDir(leaf),
		WithPolicyClock(func() time.Time { return now }),
		WithPolicyFailClosedOnUnknown(true),
	)
	defer func() { _ = store2.Close() }()
	if diag := store2.Diagnostics(); !diag.DurableStateHealthy {
		t.Fatalf("reopened store2 under 0111 ancestor unhealthy: %+v", diag)
	}
	if err := store2.Apply(makeUnixDurableDirSnap(secret, 2, now)); err != nil {
		t.Fatalf("store2.Apply: %v", err)
	}
	req4 := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	req4.Header.Set("Authorization", "Bearer "+secret)
	if dec := store2.EvaluateRequest(req4); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("post-reopen request 4 = %+v, want persisted 429 quota_exceeded", dec)
	}

	// A 0000 ancestor without search (--x) permission must still fail closed (503).
	lockedAncestor := filepath.Join(base, "data-no-traverse")
	lockedLeaf := filepath.Join(lockedAncestor, "ingress-state")
	if err := os.MkdirAll(lockedLeaf, 0o700); err != nil {
		t.Fatalf("mkdirAll %s: %v", lockedLeaf, err)
	}
	if err := os.Chmod(lockedAncestor, 0o000); err != nil {
		t.Fatalf("chmod lockedAncestor 0000: %v", err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(lockedAncestor, 0o700)
	})
	lockedStore := NewPolicyStore(
		nil,
		WithDurableStateDir(lockedLeaf),
		WithPolicyClock(func() time.Time { return now }),
		WithPolicyFailClosedOnUnknown(true),
	)
	defer func() { _ = lockedStore.Close() }()
	if diag := lockedStore.Diagnostics(); diag.DurableStateHealthy || !diag.DurableInitFailed {
		t.Fatalf("expected 0000 non-traversable ancestor to fail closed, got %+v", diag)
	}
}
