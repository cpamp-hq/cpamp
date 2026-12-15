package freshkeys

import (
	"context"
	"path/filepath"
	"testing"

	repo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/freshkeys"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
)

func TestNextPublicationVersionFallbackWithoutSettingsAndLeaseRollover(t *testing.T) {
	ctx := context.Background()

	// 1. Nil repository falls back cleanly to in-memory monotonic counter.
	nilSvc := New(nil, nil)
	v1, err := nilSvc.nextPublicationVersion(ctx, 1_760_000_000_000, 1)
	if err != nil {
		t.Fatalf("nilSvc first nextPublicationVersion: %v", err)
	}
	v2, err := nilSvc.nextPublicationVersion(ctx, 1_760_000_000_000, 1)
	if err != nil {
		t.Fatalf("nilSvc second nextPublicationVersion: %v", err)
	}
	v3, err := nilSvc.nextPublicationVersion(ctx, 1_760_000_000_000, 50)
	if err != nil {
		t.Fatalf("nilSvc minVersion bump: %v", err)
	}
	if v1 != 1 || v2 != 2 || v3 != 50 {
		t.Fatalf("nilSvc fallback sequence = (%d, %d, %d), want (1, 2, 50)", v1, v2, v3)
	}

	// 2. Lease ceiling exhaustion triggers clean rollover in SQLite settings.
	migDB, err := sqlite.Open(filepath.Join(t.TempDir(), "rollover.sqlite"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer func() { _ = migDB.Close() }()
	svc := New(repo.New(migDB), nil)
	first, err := svc.nextPublicationVersion(ctx, 1_000, 1)
	if err != nil {
		t.Fatalf("first lease: %v", err)
	}
	// Simulate reaching the leased ceiling inside the same process.
	svc.pubMu.Lock()
	svc.publicationVersion = svc.publicationCeiling
	ceiling1 := svc.publicationCeiling
	svc.pubMu.Unlock()

	rolled, err := svc.nextPublicationVersion(ctx, 500, 1)
	if err != nil {
		t.Fatalf("rollover lease: %v", err)
	}
	if rolled <= ceiling1 || rolled <= first {
		t.Fatalf("rolled version = %d, want > ceiling1 (%d) and > first (%d)", rolled, ceiling1, first)
	}
	var storedFloor string
	if err := migDB.QueryRow(`select value from settings where key = ?`, sqlite.GatewayPolicyPublicationVersionFloorKey).Scan(&storedFloor); err != nil {
		t.Fatalf("query stored floor: %v", err)
	}
	wantFloor := ceiling1 + publicationVersionBlockStride
	if storedFloor != "2001000" || wantFloor != 2_001_000 {
		t.Fatalf("storedFloor = %q (wantFloor=%d), want 2001000", storedFloor, wantFloor)
	}

	// 3. SQLite DB without settings table falls back cleanly to in-memory monotonic counter.
	if _, err := migDB.Exec(`drop table settings`); err != nil {
		t.Fatalf("drop table settings: %v", err)
	}
	noSettingsSvc := New(repo.New(migDB), nil)
	nv1, err := noSettingsSvc.nextPublicationVersion(ctx, 1_760_000_000_000, 1)
	if err != nil {
		t.Fatalf("noSettingsSvc first: %v", err)
	}
	nv2, err := noSettingsSvc.nextPublicationVersion(ctx, 1_760_000_000_000, 1)
	if err != nil {
		t.Fatalf("noSettingsSvc second: %v", err)
	}
	if nv1 != 1 || nv2 != 2 {
		t.Fatalf("noSettingsSvc fallback sequence = (%d, %d), want (1, 2)", nv1, nv2)
	}
}
