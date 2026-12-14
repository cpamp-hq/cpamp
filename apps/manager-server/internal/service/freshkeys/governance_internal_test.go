package freshkeys

import (
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	repo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/freshkeys"
)

func TestGovernanceLifecyclePolicySnapshotRevokedHistoryBounded(t *testing.T) {
	if maxPolicySnapshotRevokedHistory != 10000 {
		t.Fatalf("maxPolicySnapshotRevokedHistory = %d, want 10000", maxPolicySnapshotRevokedHistory)
	}

	// Simulate two current keys that must always be preserved in full.
	current := []PolicySnapshotKey{
		{KeyID: "key-cur-1", KeyDigest: "digest-cur-1", Lifecycle: PolicyLifecycleActive},
		{KeyID: "key-cur-2", KeyDigest: "digest-cur-2", Lifecycle: PolicyLifecyclePaused},
	}
	seen := map[string]struct{}{
		"digest-cur-1": {},
		"digest-cur-2": {},
	}

	retired := []repo.RetiredSecretHash{
		{KeyID: identity.APIKeyID("key-old"), SecretHash: "digest-old-1", RetiredAtMS: 1000},
		{KeyID: identity.APIKeyID("key-tie"), SecretHash: "digest-tie-b", RetiredAtMS: 2000},
		{KeyID: identity.APIKeyID("key-tie"), SecretHash: "digest-tie-a", RetiredAtMS: 2000},
		{KeyID: identity.APIKeyID("key-new"), SecretHash: "digest-new-1", RetiredAtMS: 3000},
		// Duplicates and empty digests must be ignored without consuming the cap.
		{KeyID: identity.APIKeyID("key-dup"), SecretHash: "digest-cur-1", RetiredAtMS: 4000},
		{KeyID: identity.APIKeyID("key-dup2"), SecretHash: "digest-new-1", RetiredAtMS: 2500},
		{KeyID: identity.APIKeyID("key-empty"), SecretHash: "", RetiredAtMS: 5000},
	}

	got := appendBoundedRetiredPolicyKeys(current, retired, seen, 3)

	// 2 current keys + 3 newest retired tombstones = 5 total.
	if len(got) != 5 {
		t.Fatalf("len(got) = %d, want 5: %+v", len(got), got)
	}
	if got[0].KeyDigest != "digest-cur-1" || got[1].KeyDigest != "digest-cur-2" {
		t.Fatalf("current keys were not preserved intact: %+v", got[:2])
	}

	wantRetiredDigests := []string{"digest-new-1", "digest-tie-a", "digest-tie-b"}
	for i, wantDigest := range wantRetiredDigests {
		entry := got[2+i]
		if entry.KeyDigest != wantDigest || entry.Lifecycle != PolicyLifecycleRevoked || entry.ExpiresAtMS != 0 {
			t.Fatalf("retired[%d] = %+v, want digest=%q lifecycle=%q expiresAtMs=0", i, entry, wantDigest, PolicyLifecycleRevoked)
		}
	}
}
