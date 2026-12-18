package freshkeys_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	repo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/freshkeys"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/security"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/freshkeys"
)

func TestGovernanceLifecycleAndInPlaceRotatePreservation(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "manager.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := sqlite.Migrate(db); err != nil {
		t.Fatalf("sqlite.Migrate: %v", err)
	}
	protector, err := security.NewProtector([]byte("governance-test-data-key-32bytes"))
	if err != nil {
		t.Fatalf("security.NewProtector: %v", err)
	}

	nowMS := int64(1700000000000)
	keyRepo := repo.New(db)
	svc := freshkeys.New(keyRepo, protector, freshkeys.WithClock(func() int64 { return nowMS }))
	ctx := context.Background()

	revInit, err := svc.PolicyRevision(ctx)
	if err != nil || revInit != 1 {
		t.Fatalf("initial PolicyRevision before create = %d (%v), want 1", revInit, err)
	}

	reqID, err := identity.NewAPIKeyID()
	if err != nil {
		t.Fatalf("NewAPIKeyID: %v", err)
	}
	created, ok, err := svc.CreateNamed(ctx, string(reqID), "Primary Key")
	if err != nil || !ok {
		t.Fatalf("CreateNamed: ok=%v err=%v", ok, err)
	}
	keyID := created.Key.ID

	rev0, err := svc.PolicyRevision(ctx)
	if err != nil || rev0 != revInit+1 {
		t.Fatalf("PolicyRevision after CreateNamed = %d (%v), want %d", rev0, err, revInit+1)
	}

	// Pause -> revision increments to 2.
	pausedKey, err := svc.Pause(ctx, string(keyID))
	if err != nil {
		t.Fatalf("Pause: %v", err)
	}
	if !pausedKey.Paused {
		t.Fatalf("expected pausedKey.Paused == true")
	}
	rev1, err := svc.PolicyRevision(ctx)
	if err != nil || rev1 != rev0+1 {
		t.Fatalf("PolicyRevision after Pause = %d (%v), want %d", rev1, err, rev0+1)
	}

	// SetExpiry -> revision increments to 3.
	expiryMS := nowMS + 300_000
	expKey, err := svc.SetExpiry(ctx, string(keyID), expiryMS)
	if err != nil {
		t.Fatalf("SetExpiry: %v", err)
	}
	if expKey.ExpiresAtMS != expiryMS || !expKey.Paused {
		t.Fatalf("after SetExpiry = (paused=%v, expiresAtMs=%d), want (true, %d)", expKey.Paused, expKey.ExpiresAtMS, expiryMS)
	}
	rev2, err := svc.PolicyRevision(ctx)
	if err != nil || rev2 != rev1+1 {
		t.Fatalf("PolicyRevision after SetExpiry = %d (%v), want %d", rev2, err, rev1+1)
	}

	// In-place rotate MUST preserve APIKeyID, paused, and expires_at_ms.
	rotReqID, err := identity.NewAPIKeyID()
	if err != nil {
		t.Fatalf("NewAPIKeyID rotate: %v", err)
	}
	staged, createdRot, err := svc.StageRotate(ctx, string(rotReqID), string(keyID))
	if err != nil || !createdRot {
		t.Fatalf("StageRotate: created=%v err=%v", createdRot, err)
	}
	op := repo.Operation{
		ID:          string(rotReqID),
		TargetID:    string(keyID),
		Mode:        "rotate",
		RunID:       "run-1",
		Generation:  "1",
		Revision:    1,
		Outcome:     repo.OutcomePending,
		Steps:       []repo.KeyStep{{Name: "rotate", State: "unattempted"}},
		CreatedAtMS: nowMS + 500,
	}
	if err := keyRepo.BeginOperation(ctx, op); err != nil {
		t.Fatalf("BeginOperation: %v", err)
	}
	op.Steps[0].State = "observed"
	op.Steps[0].Returned = true
	op.Outcome = repo.OutcomeCommitted
	op.CompletedAtMS = nowMS + 1000
	if err := keyRepo.SaveOperation(ctx, op); err != nil {
		t.Fatalf("SaveOperation: %v", err)
	}

	afterRotate, err := svc.Detail(ctx, string(keyID))
	if err != nil {
		t.Fatalf("Detail after rotate: %v", err)
	}
	if afterRotate.ID != keyID || !afterRotate.Paused || afterRotate.ExpiresAtMS != expiryMS {
		t.Fatalf("after in-place rotate = (id=%s, paused=%v, expiresAtMs=%d), want (id=%s, paused=true, expiresAtMs=%d)",
			afterRotate.ID, afterRotate.Paused, afterRotate.ExpiresAtMS, keyID, expiryMS)
	}
	if afterRotate.MaskedPreview != staged.NewPreview {
		t.Fatalf("after rotate preview = %q, want %q", afterRotate.MaskedPreview, staged.NewPreview)
	}

	rev3, err := svc.PolicyRevision(ctx)
	if err != nil || rev3 != rev2+1 {
		t.Fatalf("PolicyRevision after committed rotate = %d (%v), want %d", rev3, err, rev2+1)
	}

	// Atomic repository read returns matching revision and records.
	atomicRecords, atomicRev, err := keyRepo.ListWithPolicyRevision(ctx)
	if err != nil {
		t.Fatalf("ListWithPolicyRevision: %v", err)
	}
	if atomicRev != rev3 || len(atomicRecords) != 1 || atomicRecords[0].Identity.ID != keyID || atomicRecords[0].Hash == "" {
		t.Fatalf("ListWithPolicyRevision = (rev=%d, records=%+v), want rev=%d", atomicRev, atomicRecords, rev3)
	}

	// Snapshot shows paused while paused == true, with revision atomically bound to post-rotate state,
	// and retains the rotated-out old secret hash as revoked (P1-3) alongside generation (P1-5).
	snap, err := svc.BuildPolicySnapshot(ctx, "inst-test-1", "gen-test-1")
	if err != nil {
		t.Fatalf("BuildPolicySnapshot: %v", err)
	}
	if freshkeys.PolicySnapshotSchemaVersion != 4 {
		t.Fatalf("PolicySnapshotSchemaVersion = %d, want 4", freshkeys.PolicySnapshotSchemaVersion)
	}
	if snap.SchemaVersion != freshkeys.PolicySnapshotSchemaVersion || snap.InstallationID != "inst-test-1" || snap.Generation != "gen-test-1" || snap.Revision != rev3 || snap.GeneratedAtMS != nowMS || snap.ExpiresAtMS != nowMS+60_000 {
		t.Fatalf("unexpected snapshot header: %+v", snap)
	}
	if len(snap.Keys) != 2 || snap.Keys[0].KeyID != string(keyID) || snap.Keys[0].KeyDigest != atomicRecords[0].Hash || snap.Keys[0].Lifecycle != freshkeys.PolicyLifecyclePaused || snap.Keys[0].ExpiresAtMS != expiryMS {
		t.Fatalf("unexpected snapshot keys while paused: %+v", snap.Keys)
	}
	if snap.Keys[1].KeyID != string(keyID) || snap.Keys[1].KeyDigest == "" || snap.Keys[1].KeyDigest == atomicRecords[0].Hash || snap.Keys[1].Lifecycle != freshkeys.PolicyLifecycleRevoked {
		t.Fatalf("expected rotated-out secret digest as revoked in snapshot: %+v", snap.Keys[1])
	}

	// Resume -> active before expiry.
	resumedKey, err := svc.Resume(ctx, string(keyID))
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if resumedKey.Paused {
		t.Fatalf("expected resumedKey.Paused == false")
	}
	snap, err = svc.BuildPolicySnapshot(ctx, "inst-test-1", "gen-test-1")
	if err != nil {
		t.Fatalf("BuildPolicySnapshot after resume: %v", err)
	}
	if snap.Revision != rev3+1 {
		t.Fatalf("snapshot revision after resume = %d, want %d", snap.Revision, rev3+1)
	}
	if snap.Keys[0].Lifecycle != freshkeys.PolicyLifecycleActive {
		t.Fatalf("lifecycle after resume = %q, want active", snap.Keys[0].Lifecycle)
	}

	// Advance clock to expiry -> derived lifecycle becomes expired.
	nowMS = expiryMS
	snap, err = svc.BuildPolicySnapshot(ctx, "inst-test-1", "gen-test-1")
	if err != nil {
		t.Fatalf("BuildPolicySnapshot at expiry: %v", err)
	}
	if snap.Keys[0].Lifecycle != freshkeys.PolicyLifecycleExpired {
		t.Fatalf("lifecycle at expiry = %q, want expired", snap.Keys[0].Lifecycle)
	}

	// Clear expiry (0) -> back to active.
	clearedKey, err := svc.SetExpiry(ctx, string(keyID), 0)
	if err != nil {
		t.Fatalf("SetExpiry(0): %v", err)
	}
	if clearedKey.ExpiresAtMS != 0 {
		t.Fatalf("cleared expiresAtMs = %d, want 0", clearedKey.ExpiresAtMS)
	}
	snap, err = svc.BuildPolicySnapshot(ctx, "inst-test-1", "gen-test-1")
	if err != nil {
		t.Fatalf("BuildPolicySnapshot after clear: %v", err)
	}
	if snap.Revision != rev3+2 {
		t.Fatalf("snapshot revision after clear expiry = %d, want %d", snap.Revision, rev3+2)
	}
	if snap.Keys[0].Lifecycle != freshkeys.PolicyLifecycleActive || snap.Keys[0].ExpiresAtMS != 0 {
		t.Fatalf("unexpected key after clear expiry: %+v", snap.Keys[0])
	}

	// Negative expiry rejected with ErrRequest.
	if _, err := svc.SetExpiry(ctx, string(keyID), -1); !errors.Is(err, freshkeys.ErrRequest) {
		t.Fatalf("SetExpiry(-1) err = %v, want ErrRequest", err)
	}

	// Verify strict JSON serialization has only expected keys.
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("json.Marshal(snap): %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	if len(decoded) != 11 {
		t.Fatalf("snapshot top-level field count = %d, want 11: %s", len(decoded), string(raw))
	}
	if _, ok := decoded["usageWatermark"]; !ok {
		t.Fatalf("snapshot missing usageWatermark: %s", string(raw))
	}
	if _, ok := decoded["restoreEpoch"]; !ok {
		t.Fatalf("snapshot missing restoreEpoch: %s", string(raw))
	}
	if _, ok := decoded["publicationVersion"]; !ok {
		t.Fatalf("snapshot missing publicationVersion: %s", string(raw))
	}
	if _, ok := decoded["durableRetain"]; !ok {
		t.Fatalf("snapshot missing durableRetain: %s", string(raw))
	}
}
