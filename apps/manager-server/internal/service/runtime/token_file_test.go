package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBoundedFileRuntimeTokenSource(t *testing.T) {
	dir := t.TempDir()
	validPath := filepath.Join(dir, "runtime.token")
	if err := os.WriteFile(validPath, []byte("  rt-secret-token \n"), 0o600); err != nil {
		t.Fatalf("write valid token: %v", err)
	}

	src := NewBoundedFileRuntimeTokenSource(validPath)
	got, err := src.Token(context.Background())
	if err != nil {
		t.Fatalf("valid token read failed: %v", err)
	}
	if got != "rt-secret-token" {
		t.Fatalf("Token() = %q, want %q", got, "rt-secret-token")
	}

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := src.Token(canceledCtx); err == nil {
		t.Fatalf("expected error on canceled context")
	}

	emptyPath := filepath.Join(dir, "empty.token")
	if err := os.WriteFile(emptyPath, []byte("   \n"), 0o600); err != nil {
		t.Fatalf("write empty token: %v", err)
	}
	if _, err := NewBoundedFileRuntimeTokenSource(emptyPath).Token(context.Background()); err == nil {
		t.Fatalf("expected error on empty token file")
	}

	bigPath := filepath.Join(dir, "big.token")
	if err := os.WriteFile(bigPath, []byte(strings.Repeat("x", maxRuntimeTokenBytes+1)), 0o600); err != nil {
		t.Fatalf("write big token: %v", err)
	}
	if _, err := NewBoundedFileRuntimeTokenSource(bigPath).Token(context.Background()); err == nil {
		t.Fatalf("expected error on oversized token file")
	}

	linkPath := filepath.Join(dir, "link.token")
	if err := os.Symlink(validPath, linkPath); err == nil {
		if _, err := NewBoundedFileRuntimeTokenSource(linkPath).Token(context.Background()); err == nil {
			t.Fatalf("expected error on symlink token file")
		}
	}
}
