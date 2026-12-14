package freshkeys

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	repo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/freshkeys"
)

const (
	// PolicySnapshotPath is the Manager-internal HTTP path consumed by Ingress
	// to synchronize client key governance policy.
	PolicySnapshotPath = "/internal/governance/policy-snapshot"

	// PolicySnapshotSchemaVersion is the current wire schema version for
	// PolicySnapshot.
	PolicySnapshotSchemaVersion int = 2

	// MaxGlobalRequestBodyBytes is the hard upper bound (512 MiB) accepted for
	// global traffic maxRequestBodyBytes, matching Ingress MaxRequestBodyBytesLimit.
	MaxGlobalRequestBodyBytes int64 = resourcepolicy.MaxTrafficRequestBodyBytes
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
	PolicyLifecycleActive           = "active"
	PolicyLifecyclePaused           = "paused"
	PolicyLifecycleExpired          = "expired"
	PolicyLifecycleRevoked          = "revoked"
)

// PolicySnapshot is the strict JSON payload returned by
// GET /internal/governance/policy-snapshot.
type PolicySnapshot struct {
	SchemaVersion  int                  `json:"schemaVersion"`
	InstallationID string               `json:"installationId"`
	Generation     string               `json:"generation,omitempty"`
	Revision       int64                `json:"revision"`
	RestoreEpoch   uint64               `json:"restoreEpoch,omitempty"`
	GeneratedAtMS  int64                `json:"generatedAtMs"`
	ExpiresAtMS    int64                `json:"expiresAtMs"`
	GlobalTraffic  *GlobalTrafficLimits `json:"globalTraffic,omitempty"`
	Keys           []PolicySnapshotKey  `json:"keys"`
}

// GlobalTrafficLimits carries optional installation-wide ingress traffic bounds.
// All-zero limits are omitted from PolicySnapshot JSON.
type GlobalTrafficLimits struct {
	MaxConcurrentRequests int   `json:"maxConcurrentRequests,omitempty"`
	MaxRequestBodyBytes   int64 `json:"maxRequestBodyBytes,omitempty"`
	InvalidKeyRPM         int   `json:"invalidKeyRpm,omitempty"`
	InvalidKeyBurst       int   `json:"invalidKeyBurst,omitempty"`
}

// IsZero reports whether every global traffic limit field is zero.
func (g *GlobalTrafficLimits) IsZero() bool {
	return g == nil || (g.MaxConcurrentRequests == 0 && g.MaxRequestBodyBytes == 0 &&
		g.InvalidKeyRPM == 0 && g.InvalidKeyBurst == 0)
}

// Validate enforces the exact same global traffic limit invariants as Ingress
// ValidateGlobalTrafficLimits so Manager never emits a snapshot Ingress rejects.
func (g GlobalTrafficLimits) Validate() error {
	if g.MaxConcurrentRequests < 0 {
		return fmt.Errorf("%w: globalTraffic.maxConcurrentRequests must not be negative (%d)", ErrRequest, g.MaxConcurrentRequests)
	}
	if g.MaxRequestBodyBytes < 0 {
		return fmt.Errorf("%w: globalTraffic.maxRequestBodyBytes must not be negative (%d)", ErrRequest, g.MaxRequestBodyBytes)
	}
	if g.MaxRequestBodyBytes > MaxGlobalRequestBodyBytes {
		return fmt.Errorf("%w: globalTraffic.maxRequestBodyBytes %d exceeds maximum %d", ErrRequest, g.MaxRequestBodyBytes, MaxGlobalRequestBodyBytes)
	}
	if g.InvalidKeyRPM < 0 {
		return fmt.Errorf("%w: globalTraffic.invalidKeyRpm must not be negative (%d)", ErrRequest, g.InvalidKeyRPM)
	}
	if g.InvalidKeyBurst < 0 {
		return fmt.Errorf("%w: globalTraffic.invalidKeyBurst must not be negative (%d)", ErrRequest, g.InvalidKeyBurst)
	}
	if g.InvalidKeyBurst > 0 && g.InvalidKeyRPM <= 0 {
		return fmt.Errorf("%w: globalTraffic.invalidKeyBurst (%d) requires globalTraffic.invalidKeyRpm > 0", ErrRequest, g.InvalidKeyBurst)
	}
	return nil
}

// PolicySnapshotKey is one client key's governance entry inside PolicySnapshot.
type PolicySnapshotKey struct {
	KeyID        string                         `json:"keyId"`
	KeyDigest    string                         `json:"keyDigest"`
	Lifecycle    string                         `json:"lifecycle"`
	ExpiresAtMS  int64                          `json:"expiresAtMs"`
	Traffic      *PolicySnapshotKeyTraffic      `json:"traffic,omitempty"`
	RequestQuota *PolicySnapshotKeyRequestQuota `json:"requestQuota,omitempty"`
	ModelAccess  *PolicySnapshotKeyModelAccess  `json:"modelAccess,omitempty"`
}

// PolicySnapshotKeyTraffic carries the active policy's per-key traffic limits
// for Ingress CG-03 enforcement.
type PolicySnapshotKeyTraffic struct {
	PolicyID            string `json:"policyId,omitempty"`
	PolicyRevision      int64  `json:"policyRevision,omitempty"`
	RPM                 int    `json:"rpm,omitempty"`
	Burst               int    `json:"burst,omitempty"`
	MaxConcurrent       int    `json:"maxConcurrent,omitempty"`
	MaxRequestBodyBytes int64  `json:"maxRequestBodyBytes,omitempty"`
	RPMRuleID           string `json:"rpmRuleId,omitempty"`
	ConcurrencyRuleID   string `json:"concurrencyRuleId,omitempty"`
	BodySizeRuleID      string `json:"bodySizeRuleId,omitempty"`
}

// PolicySnapshotKeyRequestQuota carries the active policy's hard request quota
// rules for Ingress CG-04A (runtime_local) and CG-05 (crash_durable) enforcement.
type PolicySnapshotKeyRequestQuota struct {
	PolicyID       string                    `json:"policyId,omitempty"`
	PolicyRevision int64                     `json:"policyRevision,omitempty"`
	Rules          []PolicySnapshotQuotaRule `json:"rules,omitempty"`
}

// PolicySnapshotQuotaRule is one hard request quota rule inside RequestQuota.
type PolicySnapshotQuotaRule struct {
	RuleID      string                    `json:"ruleId"`
	Enforcement string                    `json:"enforcement"`
	Durability  string                    `json:"durability"`
	Limit       int64                     `json:"limit"`
	Window      PolicySnapshotQuotaWindow `json:"window"`
}

// PolicySnapshotQuotaWindow describes a fixed or rolling request quota window.
type PolicySnapshotQuotaWindow struct {
	Kind           string `json:"kind"`
	DurationMS     int64  `json:"durationMs,omitempty"`
	CalendarMonths int64  `json:"calendarMonths,omitempty"`
	AnchorMS       int64  `json:"anchorMs,omitempty"`
	Timezone       string `json:"timezone,omitempty"`
}

// PolicySnapshotKeyModelAccess carries the active policy's entry requested-model
// allowlist/denylist rule for Ingress CG-06 enforcement.
type PolicySnapshotKeyModelAccess struct {
	PolicyID             string   `json:"policyId,omitempty"`
	PolicyRevision       int64    `json:"policyRevision,omitempty"`
	RuleID               string   `json:"ruleId"`
	Mode                 string   `json:"mode"`
	Models               []string `json:"models"`
	DenyReservedPrefixes bool     `json:"denyReservedPrefixes"`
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
	globalTraffic, err := s.currentGlobalTrafficLimits()
	if err != nil {
		return PolicySnapshot{}, err
	}
	state, err := s.repo.ListPolicyStateSnapshot(ctx, maxRevokedHistory)
	if err != nil {
		return PolicySnapshot{}, err
	}
	nowMS := s.now()
	retiredCap := len(state.Retired)
	if maxRevokedHistory >= 0 && retiredCap > maxRevokedHistory {
		retiredCap = maxRevokedHistory
	}
	keys := make([]PolicySnapshotKey, 0, len(state.Records)+retiredCap)
	seenDigests := make(map[string]struct{}, len(state.Records)+retiredCap)
	for _, record := range state.Records {
		seenDigests[record.Hash] = struct{}{}
		entry := PolicySnapshotKey{
			KeyID:       string(record.Identity.ID),
			KeyDigest:   record.Hash,
			Lifecycle:   derivePolicyLifecycle(record, nowMS),
			ExpiresAtMS: record.ExpiresAtMS,
		}
		if record.Identity.Lifecycle != identity.LifecycleSuperseded && record.RevokedAtMS == 0 {
			if bound, ok := state.Traffic[record.Identity.ID]; ok {
				traffic, err := decodeSnapshotKeyTraffic(bound)
				if err != nil {
					return PolicySnapshot{}, err
				}
				entry.Traffic = traffic
			}
			if bound, ok := state.RequestQuota[record.Identity.ID]; ok {
				quota, err := decodeSnapshotKeyRequestQuota(bound)
				if err != nil {
					return PolicySnapshot{}, err
				}
				entry.RequestQuota = quota
			}
			if bound, ok := state.ModelAccess[record.Identity.ID]; ok {
				modelAccess, err := decodeSnapshotKeyModelAccess(bound)
				if err != nil {
					return PolicySnapshot{}, err
				}
				entry.ModelAccess = modelAccess
			}
		}
		keys = append(keys, entry)
	}
	keys = appendBoundedRetiredPolicyKeys(keys, state.Retired, seenDigests, maxRevokedHistory)
	return PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: installationID,
		Generation:     generation,
		Revision:       state.Revision,
		RestoreEpoch:   state.RestoreEpoch,
		GeneratedAtMS:  nowMS,
		ExpiresAtMS:    nowMS + PolicySnapshotTTLMS,
		GlobalTraffic:  globalTraffic,
		Keys:           keys,
	}, nil
}

func decodeSnapshotKeyTraffic(bound repo.BoundPolicyTraffic) (*PolicySnapshotKeyTraffic, error) {
	if bound.TrafficJSON == "" {
		return nil, nil
	}
	dec := json.NewDecoder(strings.NewReader(bound.TrafficJSON))
	dec.DisallowUnknownFields()
	var spec resourcepolicy.TrafficSpec
	if err := dec.Decode(&spec); err != nil {
		return nil, fmt.Errorf("decode bound policy traffic for %s: %w", bound.PolicyID, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("decode bound policy traffic for %s: trailing data", bound.PolicyID)
	}
	if err := spec.Validate(); err != nil {
		return nil, fmt.Errorf("invalid bound policy traffic for %s: %w", bound.PolicyID, err)
	}
	if !spec.HasLimits() {
		return nil, nil
	}
	return &PolicySnapshotKeyTraffic{
		PolicyID:            bound.PolicyID,
		PolicyRevision:      bound.PolicyRevision,
		RPM:                 spec.RPM,
		Burst:               spec.Burst,
		MaxConcurrent:       spec.MaxConcurrent,
		MaxRequestBodyBytes: spec.MaxRequestBodyBytes,
		RPMRuleID:           string(spec.RPMRuleID),
		ConcurrencyRuleID:   string(spec.ConcurrencyRuleID),
		BodySizeRuleID:      string(spec.BodySizeRuleID),
	}, nil
}

func decodeSnapshotKeyRequestQuota(bound repo.BoundPolicyRequestQuota) (*PolicySnapshotKeyRequestQuota, error) {
	if len(bound.Rules) == 0 {
		return nil, nil
	}
	policyEnforcement := resourcepolicy.Enforcement(bound.PolicyEnforcement)
	policyAction := resourcepolicy.Action(bound.PolicyAction)
	if policyEnforcement != resourcepolicy.EnforcementObserved {
		return nil, fmt.Errorf("invalid bound policy %s enforcement %q", bound.PolicyID, bound.PolicyEnforcement)
	}
	if policyAction != resourcepolicy.ActionNotify {
		return nil, fmt.Errorf("invalid bound policy %s action %q", bound.PolicyID, bound.PolicyAction)
	}
	if len(bound.Rules) > resourcepolicy.MaxRulesV2 {
		return nil, fmt.Errorf("invalid bound policy %s: %d rules exceed max %d", bound.PolicyID, len(bound.Rules), resourcepolicy.MaxRulesV2)
	}
	seenRuleIDs := make(map[resourcepolicy.RuleID]struct{}, len(bound.Rules))
	rules := make([]PolicySnapshotQuotaRule, 0, len(bound.Rules))
	for _, r := range bound.Rules {
		domainRule := resourcepolicy.QuotaRule{
			ID:          resourcepolicy.RuleID(r.RuleID),
			Metric:      resourcepolicy.Metric(r.Metric),
			Enforcement: resourcepolicy.Enforcement(r.Enforcement),
			Action:      resourcepolicy.Action(r.Action),
			Durability:  resourcepolicy.Durability(r.Durability),
			LimitValue:  r.LimitValue,
			Window: resourcepolicy.WindowSpec{
				Kind:           resourcepolicy.WindowKind(r.WindowKind),
				DurationMS:     r.DurationMS,
				CalendarMonths: r.CalendarMonths,
				AnchorAtMS:     r.AnchorAtMS,
				Timezone:       r.Timezone,
			},
		}
		if domainRule.ID == "" {
			return nil, fmt.Errorf("invalid bound quota rule for %s: missing rule_id", bound.PolicyID)
		}
		if err := domainRule.ValidateWithDefaults(policyEnforcement, policyAction); err != nil {
			return nil, fmt.Errorf("invalid bound quota rule %s for %s: %w", r.RuleID, bound.PolicyID, err)
		}
		if _, dup := seenRuleIDs[domainRule.ID]; dup {
			return nil, fmt.Errorf("invalid bound quota rule %s for %s: duplicate rule_id", r.RuleID, bound.PolicyID)
		}
		seenRuleIDs[domainRule.ID] = struct{}{}
		effEnforcement := domainRule.EffectiveEnforcement(policyEnforcement)
		if effEnforcement != resourcepolicy.EnforcementHard {
			continue
		}
		if domainRule.Metric != resourcepolicy.MetricRequest {
			return nil, fmt.Errorf("invalid bound hard quota rule %s for %s: unsupported metric %q", r.RuleID, bound.PolicyID, domainRule.Metric)
		}
		win := PolicySnapshotQuotaWindow{
			Kind:     r.WindowKind,
			Timezone: r.Timezone,
		}
		if r.DurationMS != nil {
			win.DurationMS = *r.DurationMS
		}
		if r.CalendarMonths != nil {
			win.CalendarMonths = *r.CalendarMonths
		}
		if r.AnchorAtMS != nil {
			win.AnchorMS = *r.AnchorAtMS
		}
		rules = append(rules, PolicySnapshotQuotaRule{
			RuleID:      r.RuleID,
			Enforcement: string(effEnforcement),
			Durability:  string(domainRule.EffectiveDurability()),
			Limit:       r.LimitValue,
			Window:      win,
		})
	}
	if len(rules) == 0 {
		return nil, nil
	}
	return &PolicySnapshotKeyRequestQuota{
		PolicyID:       bound.PolicyID,
		PolicyRevision: bound.PolicyRevision,
		Rules:          rules,
	}, nil
}

func decodeSnapshotKeyModelAccess(bound repo.BoundPolicyModelAccess) (*PolicySnapshotKeyModelAccess, error) {
	if bound.ModelAccessJSON == "" {
		return nil, nil
	}
	dec := json.NewDecoder(strings.NewReader(bound.ModelAccessJSON))
	dec.DisallowUnknownFields()
	var spec resourcepolicy.ModelAccessSpec
	if err := dec.Decode(&spec); err != nil {
		return nil, fmt.Errorf("decode bound policy model_access for %s: %w", bound.PolicyID, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("decode bound policy model_access for %s: trailing data", bound.PolicyID)
	}
	if err := spec.Validate(); err != nil {
		return nil, fmt.Errorf("invalid bound policy model_access for %s: %w", bound.PolicyID, err)
	}
	models := make([]string, len(spec.Models))
	copy(models, spec.Models)
	return &PolicySnapshotKeyModelAccess{
		PolicyID:             bound.PolicyID,
		PolicyRevision:       bound.PolicyRevision,
		RuleID:               string(spec.RuleID),
		Mode:                 string(spec.Mode),
		Models:               models,
		DenyReservedPrefixes: spec.DenyReservedPrefixes,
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
