package freshkeys

import (
	"cmp"
	"context"
	"errors"
	"slices"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	repo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/freshkeys"
)

const (
	// PolicySnapshotPath is the Manager-internal HTTP path consumed by Ingress
	// to synchronize client key governance policy.
	PolicySnapshotPath = "/internal/governance/policy-snapshot"

	// PolicySnapshotSchemaVersion is the current wire schema version for
	// PolicySnapshot.
	PolicySnapshotSchemaVersion int64 = 1

	// PolicySnapshotTTLMS is the validity window advertised on each generated
	// policy snapshot (60 seconds).
	PolicySnapshotTTLMS int64 = 60_000

	// PolicySnapshotMaxBytes is the hard JSON wire-size budget (4 MiB) shared
	// between Manager and Ingress for a single policy snapshot response.
	//
	// Capacity, fail-closed, and recovery contract:
	//   - All current client key records are always emitted in full and are
	//     never silently truncated.
	//   - Historical rotated-out secret tombstones are bounded at the SQL layer
	//     by maxPolicySnapshotRevokedHistory (newest-first deterministic order).
	//   - If the serialized snapshot still exceeds PolicySnapshotMaxBytes,
	//     Manager refuses to emit a partial/oversized snapshot (HTTP 503
	//     policy_snapshot_too_large); Ingress rejects >4 MiB responses
	//     (ErrPolicySnapshotTooLarge), surfaces the error on
	//     /internal/governance/status, and fails closed on missing/expired
	//     snapshots until active/current key count is reduced within budget.
	PolicySnapshotMaxBytes = 4 << 20

	// maxPolicySnapshotRevokedHistory caps the number of historical rotated-out
	// secret tombstones queried from SQLite and appended to a policy snapshot.
	maxPolicySnapshotRevokedHistory = 10000
	PolicyLifecycleActive  = "active"
	PolicyLifecyclePaused  = "paused"
	PolicyLifecycleExpired = "expired"
	PolicyLifecycleRevoked = "revoked"
)

// PolicySnapshot is the strict JSON payload returned by
// GET /internal/governance/policy-snapshot.
type PolicySnapshot struct {
	SchemaVersion  int64               `json:"schemaVersion"`
	InstallationID string              `json:"installationId"`
	Generation     string              `json:"generation,omitempty"`
	Revision       int64               `json:"revision"`
	GeneratedAtMS  int64               `json:"generatedAtMs"`
	ExpiresAtMS    int64               `json:"expiresAtMs"`
	Keys           []PolicySnapshotKey `json:"keys"`
}

// PolicySnapshotKey is one client key's governance entry inside PolicySnapshot.
type PolicySnapshotKey struct {
	KeyID       string `json:"keyId"`
	KeyDigest   string `json:"keyDigest"`
	Lifecycle   string `json:"lifecycle"`
	ExpiresAtMS int64  `json:"expiresAtMs"`
}

// Pause marks an active client key as paused and increments the governance
// policy revision.
func (s *Service) Pause(ctx context.Context, rawID string) (Key, error) {
	return s.setPaused(ctx, rawID, true)
}

// Resume clears the paused flag on a client key and increments the governance
// policy revision.
func (s *Service) Resume(ctx context.Context, rawID string) (Key, error) {
	return s.setPaused(ctx, rawID, false)
}

func (s *Service) setPaused(ctx context.Context, rawID string, paused bool) (Key, error) {
	id, err := identity.ParseAPIKeyID(rawID)
	if err != nil {
		return Key{}, ErrRequest
	}
	record, _, err := s.repo.SetPaused(ctx, id, paused, s.now())
	if err != nil {
		if errors.Is(err, repo.ErrNotFound) {
			return Key{}, ErrNotFound
		}
		if errors.Is(err, repo.ErrRetired) {
			return Key{}, ErrRetired
		}
		return Key{}, err
	}
	return public(record), nil
}

// SetExpiry updates a client key's expiration timestamp in epoch milliseconds
// (0 clears expiry) and increments the governance policy revision.
func (s *Service) SetExpiry(ctx context.Context, rawID string, expiresAtMS int64) (Key, error) {
	if expiresAtMS < 0 {
		return Key{}, ErrRequest
	}
	id, err := identity.ParseAPIKeyID(rawID)
	if err != nil {
		return Key{}, ErrRequest
	}
	record, _, err := s.repo.SetExpiry(ctx, id, expiresAtMS, s.now())
	if err != nil {
		if errors.Is(err, repo.ErrNotFound) {
			return Key{}, ErrNotFound
		}
		if errors.Is(err, repo.ErrRetired) {
			return Key{}, ErrRetired
		}
		return Key{}, err
	}
	return public(record), nil
}

// PolicyRevision returns the current monotonic governance policy revision.
func (s *Service) PolicyRevision(ctx context.Context) (int64, error) {
	return s.repo.PolicyRevision(ctx)
}

// BuildPolicySnapshot constructs the Manager-internal governance policy
// snapshot for Ingress consumption.
func (s *Service) BuildPolicySnapshot(ctx context.Context, installationID string, generation string) (PolicySnapshot, error) {
	return s.buildPolicySnapshot(ctx, installationID, generation, maxPolicySnapshotRevokedHistory)
}

func (s *Service) buildPolicySnapshot(ctx context.Context, installationID string, generation string, maxRevokedHistory int) (PolicySnapshot, error) {
	records, retired, revision, err := s.repo.ListPolicyState(ctx, maxRevokedHistory)
	if err != nil {
		return PolicySnapshot{}, err
	}
	nowMS := s.now()
	retiredCap := len(retired)
	if maxRevokedHistory >= 0 && retiredCap > maxRevokedHistory {
		retiredCap = maxRevokedHistory
	}
	keys := make([]PolicySnapshotKey, 0, len(records)+retiredCap)
	seenDigests := make(map[string]struct{}, len(records)+retiredCap)
	for _, record := range records {
		seenDigests[record.Hash] = struct{}{}
		keys = append(keys, PolicySnapshotKey{
			KeyID:       string(record.Identity.ID),
			KeyDigest:   record.Hash,
			Lifecycle:   derivePolicyLifecycle(record, nowMS),
			ExpiresAtMS: record.ExpiresAtMS,
		})
	}
	keys = appendBoundedRetiredPolicyKeys(keys, retired, seenDigests, maxRevokedHistory)
	return PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: installationID,
		Generation:     generation,
		Revision:       revision,
		GeneratedAtMS:  nowMS,
		ExpiresAtMS:    nowMS + PolicySnapshotTTLMS,
		Keys:           keys,
	}, nil
}

// appendBoundedRetiredPolicyKeys appends at most limit historical retired
// secret hashes in newest-first deterministic order (RetiredAtMS desc,
// SecretHash asc, KeyID asc), skipping empty or already-emitted digests.
func appendBoundedRetiredPolicyKeys(
	keys []PolicySnapshotKey,
	retired []repo.RetiredSecretHash,
	seenDigests map[string]struct{},
	limit int,
) []PolicySnapshotKey {
	if limit <= 0 || len(retired) == 0 {
		return keys
	}
	ordered := slices.Clone(retired)
	slices.SortFunc(ordered, func(a, b repo.RetiredSecretHash) int {
		if c := cmp.Compare(b.RetiredAtMS, a.RetiredAtMS); c != 0 {
			return c
		}
		if c := cmp.Compare(a.SecretHash, b.SecretHash); c != 0 {
			return c
		}
		return cmp.Compare(a.KeyID, b.KeyID)
	})
	added := 0
	for _, entry := range ordered {
		if added >= limit {
			break
		}
		if entry.SecretHash == "" {
			continue
		}
		if _, exists := seenDigests[entry.SecretHash]; exists {
			continue
		}
		seenDigests[entry.SecretHash] = struct{}{}
		keys = append(keys, PolicySnapshotKey{
			KeyID:       string(entry.KeyID),
			KeyDigest:   entry.SecretHash,
			Lifecycle:   PolicyLifecycleRevoked,
			ExpiresAtMS: 0,
		})
		added++
	}
	return keys
}

func derivePolicyLifecycle(record repo.Record, nowMS int64) string {
	if record.Identity.Lifecycle == identity.LifecycleSuperseded || record.RevokedAtMS > 0 {
		return PolicyLifecycleRevoked
	}
	if record.Paused {
		return PolicyLifecyclePaused
	}
	if record.ExpiresAtMS > 0 && nowMS >= record.ExpiresAtMS {
		return PolicyLifecycleExpired
	}
	return PolicyLifecycleActive
}

