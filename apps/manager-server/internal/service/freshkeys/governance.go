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

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/application/quotaevaluation"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	repo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/freshkeys"
)

type UsageFreshnessSnapshot = quotaevaluation.UsageFreshnessSnapshot
type UsageFreshnessProbe = quotaevaluation.UsageFreshnessProbe
type UsageWatermark = quotaevaluation.UsageWatermark

const (
	// PolicySnapshotPath is the Manager-internal HTTP path consumed by Ingress
	// to synchronize client key governance policy.
	PolicySnapshotPath = "/internal/governance/policy-snapshot"

	// PolicySnapshotSchemaVersion is the current wire schema version for
	// PolicySnapshot.
	PolicySnapshotSchemaVersion   int = 4
	PolicySnapshotSchemaVersionV3 int = 3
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
	SchemaVersion      int                          `json:"schemaVersion"`
	InstallationID     string                       `json:"installationId"`
	Generation         string                       `json:"generation,omitempty"`
	Revision           int64                        `json:"revision"`
	PublicationVersion int64                        `json:"publicationVersion,omitempty"`
	RestoreEpoch       uint64                       `json:"restoreEpoch,omitempty"`
	GeneratedAtMS      int64                        `json:"generatedAtMs"`
	ExpiresAtMS        int64                        `json:"expiresAtMs"`
	UsageWatermark     *UsageWatermark              `json:"usageWatermark,omitempty"`
	GlobalAccess       *PolicySnapshotGlobalAccess  `json:"globalAccess,omitempty"`
	GlobalTraffic      *GlobalTrafficLimits         `json:"globalTraffic,omitempty"`
	Pools              []PolicySnapshotPool         `json:"pools,omitempty"`
	Keys               []PolicySnapshotKey          `json:"keys"`
	DurableRetain      *PolicySnapshotDurableRetain `json:"durableRetain,omitempty"`
}

// PolicySnapshotDurableRetain enumerates every non-revoked key ID and every
// existing policy/pool quota rule ID so Ingress can prune retired/deleted
// durable quota entries without purging temporarily paused/disabled/unbound state.
type PolicySnapshotDurableRetain struct {
	LiveKeyIDs         []string `json:"liveKeyIds,omitempty"`
	LivePolicyRuleKeys []string `json:"livePolicyRuleKeys,omitempty"`
	LivePoolRuleKeys   []string `json:"livePoolRuleKeys,omitempty"`
}

// PolicySnapshotIPAccess carries global IP allowlist/denylist configuration.
type PolicySnapshotIPAccess struct {
	RuleID string   `json:"ruleId"`
	Mode   string   `json:"mode"`
	CIDRs  []string `json:"cidrs"`
}

// PolicySnapshotEndpointAccess carries global protocol/path ACL configuration.
type PolicySnapshotEndpointAccess struct {
	RuleID                     string   `json:"ruleId"`
	Mode                       string   `json:"mode"`
	Protocols                  []string `json:"protocols,omitempty"`
	Endpoints                  []string `json:"endpoints,omitempty"`
	DenyUngovernedSpecialPaths bool     `json:"denyUngovernedSpecialPaths,omitempty"`
}

// PolicySnapshotScheduleWindow carries one active-hours weekday window.
type PolicySnapshotScheduleWindow struct {
	Days        []int `json:"days"`
	StartMinute int   `json:"startMinute"`
	EndMinute   int   `json:"endMinute"`
}

// PolicySnapshotScheduleAccess carries global schedule (active hours) ACL configuration.
type PolicySnapshotScheduleAccess struct {
	RuleID   string                         `json:"ruleId"`
	Mode     string                         `json:"mode"`
	Timezone string                         `json:"timezone"`
	Windows  []PolicySnapshotScheduleWindow `json:"windows"`
}

// PolicySnapshotAnomalyIPBan carries global anomaly-rate temporary IP ban settings.
type PolicySnapshotAnomalyIPBan struct {
	RuleID             string   `json:"ruleId"`
	Enabled            bool     `json:"enabled"`
	FailureThreshold   int      `json:"failureThreshold"`
	WindowSeconds      int      `json:"windowSeconds"`
	BanDurationSeconds int      `json:"banDurationSeconds"`
	MaxTrackedIPs      int      `json:"maxTrackedIps,omitempty"`
	ExemptCIDRs        []string `json:"exemptCidrs,omitempty"`
}

// PolicySnapshotGlobalAccess carries installation-wide IP, endpoint, schedule ACLs, and anomaly IP ban config.
type PolicySnapshotGlobalAccess struct {
	IPAccess       *PolicySnapshotIPAccess       `json:"ipAccess,omitempty"`
	EndpointAccess *PolicySnapshotEndpointAccess `json:"endpointAccess,omitempty"`
	ScheduleAccess *PolicySnapshotScheduleAccess `json:"scheduleAccess,omitempty"`
	AnomalyIPBan   *PolicySnapshotAnomalyIPBan   `json:"anomalyIpBan,omitempty"`
}

// GlobalTrafficLimits carries optional installation-wide ingress traffic bounds.
// All-zero limits are omitted from PolicySnapshot JSON.
type GlobalTrafficLimits struct {
	MaxConcurrentRequests int   `json:"maxConcurrentRequests,omitempty"`
	MaxRequestBodyBytes   int64 `json:"maxRequestBodyBytes,omitempty"`
	InvalidKeyRPM         int   `json:"invalidKeyRpm,omitempty"`
	InvalidKeyBurst       int   `json:"invalidKeyBurst,omitempty"`
	GlobalRPM             int   `json:"globalRpm,omitempty"`
	GlobalBurst           int   `json:"globalBurst,omitempty"`
	GlobalRPS             int   `json:"globalRps,omitempty"`
	GlobalRPSBurst        int   `json:"globalRpsBurst,omitempty"`
	MaxWSConnections      int   `json:"maxWsConnections,omitempty"`
	IPRPM                 int   `json:"ipRpm,omitempty"`
	IPBurst               int   `json:"ipBurst,omitempty"`
	IPRPS                 int   `json:"ipRps,omitempty"`
	IPRPSBurst            int   `json:"ipRpsBurst,omitempty"`
	IPMaxConcurrent       int   `json:"ipMaxConcurrent,omitempty"`
	QueueMaxDepth         int   `json:"queueMaxDepth,omitempty"`
	QueueTimeoutMs        int   `json:"queueTimeoutMs,omitempty"`
}

// IsZero reports whether every global traffic limit field is zero.
func (g *GlobalTrafficLimits) IsZero() bool {
	return g == nil || (g.MaxConcurrentRequests == 0 && g.MaxRequestBodyBytes == 0 &&
		g.InvalidKeyRPM == 0 && g.InvalidKeyBurst == 0 &&
		g.GlobalRPM == 0 && g.GlobalBurst == 0 &&
		g.GlobalRPS == 0 && g.GlobalRPSBurst == 0 &&
		g.MaxWSConnections == 0 &&
		g.IPRPM == 0 && g.IPBurst == 0 &&
		g.IPRPS == 0 && g.IPRPSBurst == 0 &&
		g.IPMaxConcurrent == 0 &&
		g.QueueMaxDepth == 0 &&
		g.QueueTimeoutMs == 0)
}

// Validate enforces the exact same global traffic limit invariants as Ingress
// ValidateGlobalTrafficLimits so Manager never emits a snapshot Ingress rejects.
func (g GlobalTrafficLimits) Validate() error {
	spec := resourcepolicy.GlobalTrafficSpec{
		MaxConcurrentRequests: g.MaxConcurrentRequests,
		MaxRequestBodyBytes:   g.MaxRequestBodyBytes,
		InvalidKeyRPM:         g.InvalidKeyRPM,
		InvalidKeyBurst:       g.InvalidKeyBurst,
		GlobalRPM:             g.GlobalRPM,
		GlobalBurst:           g.GlobalBurst,
		GlobalRPS:             g.GlobalRPS,
		GlobalRPSBurst:        g.GlobalRPSBurst,
		MaxWSConnections:      g.MaxWSConnections,
		IPRPM:                 g.IPRPM,
		IPBurst:               g.IPBurst,
		IPRPS:                 g.IPRPS,
		IPRPSBurst:            g.IPRPSBurst,
		IPMaxConcurrent:       g.IPMaxConcurrent,
		QueueMaxDepth:         g.QueueMaxDepth,
		QueueTimeoutMs:        g.QueueTimeoutMs,
	}
	if err := spec.Validate(); err != nil {
		return fmt.Errorf("%w: %v", ErrRequest, err)
	}
	return nil
}

// PolicySnapshotPool carries one active shared quota pool and its hard/soft state.
type PolicySnapshotPool struct {
	PoolID       string                    `json:"poolId"`
	PoolRevision int64                     `json:"poolRevision"`
	RequestQuota []PolicySnapshotQuotaRule `json:"requestQuota,omitempty"`
	SoftQuota    []PolicySnapshotSoftHold  `json:"softQuota,omitempty"`
}

// PolicySnapshotKey is one client key's governance entry inside PolicySnapshot.
type PolicySnapshotKey struct {
	KeyID          string                           `json:"keyId"`
	KeyDigest      string                           `json:"keyDigest"`
	Lifecycle      string                           `json:"lifecycle"`
	ExpiresAtMS    int64                            `json:"expiresAtMs"`
	PoolIDs        []string                         `json:"poolIds,omitempty"`
	IPAccess       *PolicySnapshotKeyIPAccess       `json:"ipAccess,omitempty"`
	EndpointAccess *PolicySnapshotKeyEndpointAccess `json:"endpointAccess,omitempty"`
	ScheduleAccess *PolicySnapshotKeyScheduleAccess `json:"scheduleAccess,omitempty"`
	Traffic        *PolicySnapshotKeyTraffic        `json:"traffic,omitempty"`
	RequestQuota   *PolicySnapshotKeyRequestQuota   `json:"requestQuota,omitempty"`
	SoftQuota      *PolicySnapshotKeySoftQuota      `json:"softQuota,omitempty"`
	ModelAccess    *PolicySnapshotKeyModelAccess    `json:"modelAccess,omitempty"`
}

// PolicySnapshotKeyIPAccess carries per-key IP allowlist/denylist rules.
type PolicySnapshotKeyIPAccess struct {
	PolicyID       string   `json:"policyId"`
	PolicyRevision int64    `json:"policyRevision"`
	RuleID         string   `json:"ruleId"`
	Mode           string   `json:"mode"`
	CIDRs          []string `json:"cidrs"`
}

// PolicySnapshotKeyEndpointAccess carries per-key protocol/endpoint ACL rules.
type PolicySnapshotKeyEndpointAccess struct {
	PolicyID                   string   `json:"policyId"`
	PolicyRevision             int64    `json:"policyRevision"`
	RuleID                     string   `json:"ruleId"`
	Mode                       string   `json:"mode"`
	Protocols                  []string `json:"protocols,omitempty"`
	Endpoints                  []string `json:"endpoints,omitempty"`
	DenyUngovernedSpecialPaths bool     `json:"denyUngovernedSpecialPaths,omitempty"`
}

// PolicySnapshotKeyScheduleAccess carries per-key schedule (active hours) ACL rules.
type PolicySnapshotKeyScheduleAccess struct {
	PolicyID       string                         `json:"policyId"`
	PolicyRevision int64                          `json:"policyRevision"`
	RuleID         string                         `json:"ruleId"`
	Mode           string                         `json:"mode"`
	Timezone       string                         `json:"timezone"`
	Windows        []PolicySnapshotScheduleWindow `json:"windows"`
}

// PolicySnapshotModelTraffic carries per-model ingress traffic limits.
type PolicySnapshotModelTraffic struct {
	RuleID        string `json:"ruleId"`
	Model         string `json:"model"`
	RPM           int    `json:"rpm,omitempty"`
	Burst         int    `json:"burst,omitempty"`
	RPS           int    `json:"rps,omitempty"`
	RPSBurst      int    `json:"rpsBurst,omitempty"`
	MaxConcurrent int    `json:"maxConcurrent,omitempty"`
}

// PolicySnapshotKeyTraffic carries the active policy's per-key traffic limits
// for Ingress CG-03 / RG-02 enforcement.
type PolicySnapshotKeyTraffic struct {
	PolicyID            string                       `json:"policyId,omitempty"`
	PolicyRevision      int64                        `json:"policyRevision,omitempty"`
	RPM                 int                          `json:"rpm,omitempty"`
	Burst               int                          `json:"burst,omitempty"`
	RPS                 int                          `json:"rps,omitempty"`
	RPSBurst            int                          `json:"rpsBurst,omitempty"`
	MaxConcurrent       int                          `json:"maxConcurrent,omitempty"`
	MaxWSConnections    int                          `json:"maxWsConnections,omitempty"`
	MaxRequestBodyBytes int64                        `json:"maxRequestBodyBytes,omitempty"`
	QueueMaxDepth       int                          `json:"queueMaxDepth,omitempty"`
	QueueTimeoutMs      int                          `json:"queueTimeoutMs,omitempty"`
	RPMRuleID           string                       `json:"rpmRuleId,omitempty"`
	RPSRuleID           string                       `json:"rpsRuleId,omitempty"`
	ConcurrencyRuleID   string                       `json:"concurrencyRuleId,omitempty"`
	WSConnectionsRuleID string                       `json:"wsConnectionsRuleId,omitempty"`
	BodySizeRuleID      string                       `json:"bodySizeRuleId,omitempty"`
	ModelLimits         []PolicySnapshotModelTraffic `json:"modelLimits,omitempty"`
}

// PolicySnapshotKeyRequestQuota carries the active policy's hard request quota
// rules for Ingress CG-04A (runtime_local) and CG-05 (crash_durable) enforcement.
type PolicySnapshotKeyRequestQuota struct {
	PolicyID       string                    `json:"policyId"`
	PolicyRevision int64                     `json:"policyRevision"`
	Rules          []PolicySnapshotQuotaRule `json:"rules"`
}

// PolicySnapshotQuotaRule is one hard request quota rule inside RequestQuota.
type PolicySnapshotQuotaRule struct {
	RuleID           string                    `json:"ruleId"`
	Enforcement      string                    `json:"enforcement"`
	Durability       string                    `json:"durability"`
	Limit            int64                     `json:"limit"`
	ModelSelector    string                    `json:"modelSelector,omitempty"`
	FirstUseAnchorMS int64                     `json:"firstUseAnchorMs,omitempty"`
	Window           PolicySnapshotQuotaWindow `json:"window"`
}

// PolicySnapshotQuotaWindow describes a fixed, rolling, lifetime, or first_use quota window.
type PolicySnapshotQuotaWindow struct {
	Kind           string `json:"kind"`
	DurationMS     int64  `json:"durationMs,omitempty"`
	CalendarMonths int64  `json:"calendarMonths,omitempty"`
	AnchorMS       int64  `json:"anchorMs,omitempty"`
	Timezone       string `json:"timezone,omitempty"`
}

// PolicySnapshotKeySoftQuota carries active soft quota holds projected onto a key.
type PolicySnapshotKeySoftQuota struct {
	PolicyID       string                   `json:"policyId"`
	PolicyRevision int64                    `json:"policyRevision"`
	Holds          []PolicySnapshotSoftHold `json:"holds,omitempty"`
}

// PolicySnapshotSoftHold is one active blocked or coverage_blocked soft hold.
type PolicySnapshotSoftHold struct {
	RuleID         string `json:"ruleId"`
	Metric         string `json:"metric"`
	ModelSelector  string `json:"modelSelector,omitempty"`
	State          string `json:"state"`
	Reason         string `json:"reason"`
	CoverageStatus string `json:"coverageStatus"`
	Limit          int64  `json:"limit"`
	Used           int64  `json:"used,omitempty"`
	WindowStartMS  int64  `json:"windowStartMs,omitempty"`
	WindowEndMS    int64  `json:"windowEndMs,omitempty"`
	ResumesAtMS    int64  `json:"resumesAtMs,omitempty"`
}

// PolicySnapshotKeyModelAccess carries the active policy's entry requested-model
// allowlist/denylist rule for Ingress CG-06 enforcement.
type PolicySnapshotKeyModelAccess struct {
	PolicyID             string   `json:"policyId"`
	PolicyRevision       int64    `json:"policyRevision"`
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
	return s.attachGovernanceSummary(ctx, public(record)), nil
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
	return s.attachGovernanceSummary(ctx, public(record)), nil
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
	var (
		globalOverride   *GlobalTrafficLimits
		nowMS            int64
		state            repo.PolicyStateSnapshot
		pubVersion       int64
		afterObservation func(pubVersion, revision int64)
	)
	if err := func() error {
		s.pubMu.Lock()
		defer s.pubMu.Unlock()

		if err := ctx.Err(); err != nil {
			return err
		}
		var err error
		globalOverride, err = s.currentGlobalTrafficLimits()
		if err != nil {
			return err
		}
		nowMS = s.now()
		freshnessSnap := quotaevaluation.ResolveFreshnessSnapshot(ctx, s.freshnessProbe)
		state, err = s.repo.ListPolicyStateSnapshotWithFreshness(ctx, maxRevokedHistory, nowMS, freshnessSnap)
		if err != nil {
			return err
		}
		if len(state.PendingFirstUseAnchors) > 0 {
			winners, err := s.repo.EnsureFirstUseAnchors(ctx, state.PendingFirstUseAnchors, nowMS)
			if err != nil {
				return err
			}
			if anchorSeedsDiffer(state.PendingFirstUseAnchors, winners) {
				state, err = s.repo.ListPolicyStateSnapshotWithFreshness(ctx, maxRevokedHistory, nowMS, freshnessSnap)
				if err != nil {
					return err
				}
				if len(state.PendingFirstUseAnchors) > 0 {
					if _, err := s.repo.EnsureFirstUseAnchors(ctx, state.PendingFirstUseAnchors, nowMS); err != nil {
						return err
					}
				}
			}
		}
		pubVersion, err = s.nextPublicationVersionLocked(ctx, nowMS, state.Revision)
		if err != nil {
			return err
		}
		afterObservation = s.afterSnapshotObservation
		return nil
	}(); err != nil {
		return PolicySnapshot{}, err
	}
	if afterObservation != nil {
		afterObservation(pubVersion, state.Revision)
	}

	mergedGlobalTraffic := mergeGlobalTrafficLimits(state.GlobalConfig.GlobalTraffic, globalOverride)
	globalAccess := convertSnapshotGlobalAccess(state.GlobalConfig.GlobalAccess)
	pools, err := buildSnapshotPools(state.Pools)
	if err != nil {
		return PolicySnapshot{}, err
	}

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
			if poolIDs := state.KeyPoolIDs[record.Identity.ID]; len(poolIDs) > 0 {
				entry.PoolIDs = make([]string, len(poolIDs))
				for i, pid := range poolIDs {
					entry.PoolIDs[i] = string(pid)
				}
			}
			if bound, ok := state.IPAccess[record.Identity.ID]; ok {
				ipAccess, err := decodeSnapshotKeyIPAccess(bound)
				if err != nil {
					return PolicySnapshot{}, err
				}
				entry.IPAccess = ipAccess
			}
			if bound, ok := state.EndpointAccess[record.Identity.ID]; ok {
				epAccess, err := decodeSnapshotKeyEndpointAccess(bound)
				if err != nil {
					return PolicySnapshot{}, err
				}
				entry.EndpointAccess = epAccess
			}
			if bound, ok := state.ScheduleAccess[record.Identity.ID]; ok {
				schedAccess, err := decodeSnapshotKeyScheduleAccess(bound)
				if err != nil {
					return PolicySnapshot{}, err
				}
				entry.ScheduleAccess = schedAccess
			}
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
				if holds := toSnapshotSoftHolds(state.KeySoftEvaluations[record.Identity.ID]); len(holds) > 0 {
					entry.SoftQuota = &PolicySnapshotKeySoftQuota{
						PolicyID:       bound.PolicyID,
						PolicyRevision: bound.PolicyRevision,
						Holds:          holds,
					}
				}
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
	wm := state.Watermark
	durableRetain := &PolicySnapshotDurableRetain{
		LiveKeyIDs:         slices.Clone(state.DurableRetain.LiveKeyIDs),
		LivePolicyRuleKeys: slices.Clone(state.DurableRetain.LivePolicyRuleKeys),
		LivePoolRuleKeys:   slices.Clone(state.DurableRetain.LivePoolRuleKeys),
	}
	return PolicySnapshot{
		SchemaVersion:      PolicySnapshotSchemaVersion,
		InstallationID:     installationID,
		Generation:         generation,
		Revision:           state.Revision,
		PublicationVersion: pubVersion,
		RestoreEpoch:       state.RestoreEpoch,
		GeneratedAtMS:      nowMS,
		ExpiresAtMS:        nowMS + PolicySnapshotTTLMS,
		UsageWatermark:     &wm,
		GlobalAccess:       globalAccess,
		GlobalTraffic:      mergedGlobalTraffic,
		Pools:              pools,
		Keys:               keys,
		DurableRetain:      durableRetain,
	}, nil
}

func anchorSeedsDiffer(seeds []quotaevaluation.FirstUseAnchorSeed, winners map[repo.FirstUseAnchorKey]int64) bool {
	for _, seed := range seeds {
		winner, ok := winners[repo.FirstUseAnchorKey{
			SubjectType: seed.SubjectType,
			SubjectID:   seed.SubjectID,
			Basis:       seed.Basis,
		}]
		if ok && winner > 0 && winner != seed.FirstUsedAtMS {
			return true
		}
	}
	return false
}

func mergeGlobalTrafficLimits(persisted *resourcepolicy.GlobalTrafficSpec, override *GlobalTrafficLimits) *GlobalTrafficLimits {
	var merged GlobalTrafficLimits
	if persisted != nil {
		merged = GlobalTrafficLimits{
			MaxConcurrentRequests: persisted.MaxConcurrentRequests,
			MaxRequestBodyBytes:   persisted.MaxRequestBodyBytes,
			InvalidKeyRPM:         persisted.InvalidKeyRPM,
			InvalidKeyBurst:       persisted.InvalidKeyBurst,
			GlobalRPM:             persisted.GlobalRPM,
			GlobalBurst:           persisted.GlobalBurst,
			GlobalRPS:             persisted.GlobalRPS,
			GlobalRPSBurst:        persisted.GlobalRPSBurst,
			MaxWSConnections:      persisted.MaxWSConnections,
			IPRPM:                 persisted.IPRPM,
			IPBurst:               persisted.IPBurst,
			IPRPS:                 persisted.IPRPS,
			IPRPSBurst:            persisted.IPRPSBurst,
			IPMaxConcurrent:       persisted.IPMaxConcurrent,
			QueueMaxDepth:         persisted.QueueMaxDepth,
			QueueTimeoutMs:        persisted.QueueTimeoutMs,
		}
	}
	if override != nil {
		if override.MaxConcurrentRequests > 0 {
			merged.MaxConcurrentRequests = override.MaxConcurrentRequests
		}
		if override.MaxRequestBodyBytes > 0 {
			merged.MaxRequestBodyBytes = override.MaxRequestBodyBytes
		}
		if override.InvalidKeyRPM > 0 {
			merged.InvalidKeyRPM = override.InvalidKeyRPM
		}
		if override.InvalidKeyBurst > 0 {
			merged.InvalidKeyBurst = override.InvalidKeyBurst
		}
		if override.GlobalRPM > 0 {
			merged.GlobalRPM = override.GlobalRPM
		}
		if override.GlobalBurst > 0 {
			merged.GlobalBurst = override.GlobalBurst
		}
		if override.GlobalRPS > 0 {
			merged.GlobalRPS = override.GlobalRPS
		}
		if override.GlobalRPSBurst > 0 {
			merged.GlobalRPSBurst = override.GlobalRPSBurst
		}
		if override.MaxWSConnections > 0 {
			merged.MaxWSConnections = override.MaxWSConnections
		}
		if override.IPRPM > 0 {
			merged.IPRPM = override.IPRPM
		}
		if override.IPBurst > 0 {
			merged.IPBurst = override.IPBurst
		}
		if override.IPRPS > 0 {
			merged.IPRPS = override.IPRPS
		}
		if override.IPRPSBurst > 0 {
			merged.IPRPSBurst = override.IPRPSBurst
		}
		if override.IPMaxConcurrent > 0 {
			merged.IPMaxConcurrent = override.IPMaxConcurrent
		}
		if override.QueueMaxDepth > 0 {
			merged.QueueMaxDepth = override.QueueMaxDepth
		}
		if override.QueueTimeoutMs > 0 {
			merged.QueueTimeoutMs = override.QueueTimeoutMs
		}
	}
	if merged.IsZero() {
		return nil
	}
	return &merged
}

func convertSnapshotGlobalAccess(ga *resourcepolicy.GlobalAccessSpec) *PolicySnapshotGlobalAccess {
	if ga == nil || ga.IsZero() {
		return nil
	}
	out := &PolicySnapshotGlobalAccess{}
	if ga.IPAccess != nil {
		out.IPAccess = &PolicySnapshotIPAccess{
			RuleID: string(ga.IPAccess.RuleID),
			Mode:   string(ga.IPAccess.Mode),
			CIDRs:  append([]string{}, ga.IPAccess.CIDRs...),
		}
	}
	if ga.EndpointAccess != nil {
		ep := &PolicySnapshotEndpointAccess{
			RuleID:                     string(ga.EndpointAccess.RuleID),
			Mode:                       string(ga.EndpointAccess.Mode),
			DenyUngovernedSpecialPaths: ga.EndpointAccess.DenyUngovernedSpecialPaths,
		}
		if len(ga.EndpointAccess.Protocols) > 0 {
			ep.Protocols = append([]string{}, ga.EndpointAccess.Protocols...)
		}
		if len(ga.EndpointAccess.Endpoints) > 0 {
			ep.Endpoints = append([]string{}, ga.EndpointAccess.Endpoints...)
		}
		out.EndpointAccess = ep
	}
	if ga.ScheduleAccess != nil {
		out.ScheduleAccess = &PolicySnapshotScheduleAccess{
			RuleID:   string(ga.ScheduleAccess.RuleID),
			Mode:     string(ga.ScheduleAccess.Mode),
			Timezone: ga.ScheduleAccess.Timezone,
			Windows:  toSnapshotScheduleWindows(ga.ScheduleAccess.Windows),
		}
	}
	if ga.AnomalyIPBan != nil {
		ab := &PolicySnapshotAnomalyIPBan{
			RuleID:             string(ga.AnomalyIPBan.RuleID),
			Enabled:            ga.AnomalyIPBan.Enabled,
			FailureThreshold:   ga.AnomalyIPBan.FailureThreshold,
			WindowSeconds:      ga.AnomalyIPBan.WindowSeconds,
			BanDurationSeconds: ga.AnomalyIPBan.BanDurationSeconds,
			MaxTrackedIPs:      ga.AnomalyIPBan.MaxTrackedIPs,
		}
		if len(ga.AnomalyIPBan.ExemptCIDRs) > 0 {
			ab.ExemptCIDRs = append([]string{}, ga.AnomalyIPBan.ExemptCIDRs...)
		}
		out.AnomalyIPBan = ab
	}
	return out
}

func toSnapshotSoftHolds(evals []quotaevaluation.SoftRuleEvaluation) []PolicySnapshotSoftHold {
	if len(evals) == 0 {
		return nil
	}
	holds := make([]PolicySnapshotSoftHold, 0, len(evals))
	for _, ev := range evals {
		if !ev.Blocked {
			continue
		}
		holds = append(holds, PolicySnapshotSoftHold{
			RuleID:         string(ev.RuleID),
			Metric:         string(ev.Metric),
			ModelSelector:  ev.ModelSelector,
			State:          ev.State,
			Reason:         ev.Reason,
			CoverageStatus: ev.CoverageStatus,
			Limit:          ev.Limit,
			Used:           ev.Used,
			WindowStartMS:  ev.WindowStartMS,
			WindowEndMS:    ev.WindowEndMS,
			ResumesAtMS:    ev.ResumesAtMS,
		})
	}
	return holds
}

func buildSnapshotPools(poolSnaps []repo.BoundPoolSnapshot) ([]PolicySnapshotPool, error) {
	if len(poolSnaps) == 0 {
		return nil, nil
	}
	out := make([]PolicySnapshotPool, 0, len(poolSnaps))
	for _, ps := range poolSnaps {
		pool := ps.Pool
		if pool.State != resourcepolicy.StateActive {
			continue
		}
		var hardRules []PolicySnapshotQuotaRule
		for _, r := range pool.Rules {
			effEnf := r.EffectiveEnforcement(resourcepolicy.EnforcementObserved)
			if effEnf != resourcepolicy.EnforcementHard {
				continue
			}
			if r.Metric != resourcepolicy.MetricRequest {
				return nil, fmt.Errorf("invalid pool %s hard quota rule %s: unsupported metric %q", pool.ID, r.ID, r.Metric)
			}
			win := PolicySnapshotQuotaWindow{
				Kind:     string(r.Window.Kind),
				Timezone: r.Window.Timezone,
			}
			if r.Window.DurationMS != nil {
				win.DurationMS = *r.Window.DurationMS
			}
			if r.Window.CalendarMonths != nil {
				win.CalendarMonths = *r.Window.CalendarMonths
			}
			if r.Window.AnchorAtMS != nil {
				win.AnchorMS = *r.Window.AnchorAtMS
			}
			hardRules = append(hardRules, PolicySnapshotQuotaRule{
				RuleID:           string(r.ID),
				Enforcement:      string(effEnf),
				Durability:       string(r.EffectiveDurability()),
				Limit:            r.LimitValue,
				ModelSelector:    r.ModelSelector,
				FirstUseAnchorMS: ps.FirstUseAnchors[r.ID],
				Window:           win,
			})
		}
		out = append(out, PolicySnapshotPool{
			PoolID:       string(pool.ID),
			PoolRevision: int64(pool.Revision),
			RequestQuota: hardRules,
			SoftQuota:    toSnapshotSoftHolds(ps.SoftEvaluations),
		})
	}
	return out, nil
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
	var modelLimits []PolicySnapshotModelTraffic
	if len(spec.ModelLimits) > 0 {
		modelLimits = make([]PolicySnapshotModelTraffic, len(spec.ModelLimits))
		for i, ml := range spec.ModelLimits {
			modelLimits[i] = PolicySnapshotModelTraffic{
				RuleID:        string(ml.RuleID),
				Model:         ml.Model,
				RPM:           ml.RPM,
				Burst:         ml.Burst,
				RPS:           ml.RPS,
				RPSBurst:      ml.RPSBurst,
				MaxConcurrent: ml.MaxConcurrent,
			}
		}
	}
	return &PolicySnapshotKeyTraffic{
		PolicyID:            bound.PolicyID,
		PolicyRevision:      bound.PolicyRevision,
		RPM:                 spec.RPM,
		Burst:               spec.Burst,
		RPS:                 spec.RPS,
		RPSBurst:            spec.RPSBurst,
		MaxConcurrent:       spec.MaxConcurrent,
		MaxWSConnections:    spec.MaxWSConnections,
		MaxRequestBodyBytes: spec.MaxRequestBodyBytes,
		QueueMaxDepth:       spec.QueueMaxDepth,
		QueueTimeoutMs:      spec.QueueTimeoutMs,
		RPMRuleID:           string(spec.RPMRuleID),
		RPSRuleID:           string(spec.RPSRuleID),
		ConcurrencyRuleID:   string(spec.ConcurrencyRuleID),
		WSConnectionsRuleID: string(spec.WSConnectionsRuleID),
		BodySizeRuleID:      string(spec.BodySizeRuleID),
		ModelLimits:         modelLimits,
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
			ID:            resourcepolicy.RuleID(r.RuleID),
			Metric:        resourcepolicy.Metric(r.Metric),
			Enforcement:   resourcepolicy.Enforcement(r.Enforcement),
			Action:        resourcepolicy.Action(r.Action),
			Durability:    resourcepolicy.Durability(r.Durability),
			LimitValue:    r.LimitValue,
			ModelSelector: r.ModelSelector,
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
			RuleID:           r.RuleID,
			Enforcement:      string(effEnforcement),
			Durability:       string(domainRule.EffectiveDurability()),
			Limit:            r.LimitValue,
			ModelSelector:    r.ModelSelector,
			FirstUseAnchorMS: r.FirstUseAnchorMS,
			Window:           win,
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

func decodeSnapshotKeyIPAccess(bound repo.BoundPolicyIPAccess) (*PolicySnapshotKeyIPAccess, error) {
	if bound.IPAccessJSON == "" {
		return nil, nil
	}
	dec := json.NewDecoder(strings.NewReader(bound.IPAccessJSON))
	dec.DisallowUnknownFields()
	var spec resourcepolicy.IPAccessSpec
	if err := dec.Decode(&spec); err != nil {
		return nil, fmt.Errorf("decode bound policy ip_access for %s: %w", bound.PolicyID, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("decode bound policy ip_access for %s: trailing data", bound.PolicyID)
	}
	if spec.CIDRs == nil {
		spec.CIDRs = []string{}
	}
	if err := spec.Validate(); err != nil {
		return nil, fmt.Errorf("invalid bound policy ip_access for %s: %w", bound.PolicyID, err)
	}
	cidrs := make([]string, len(spec.CIDRs))
	copy(cidrs, spec.CIDRs)
	return &PolicySnapshotKeyIPAccess{
		PolicyID:       bound.PolicyID,
		PolicyRevision: bound.PolicyRevision,
		RuleID:         string(spec.RuleID),
		Mode:           string(spec.Mode),
		CIDRs:          cidrs,
	}, nil
}

func decodeSnapshotKeyEndpointAccess(bound repo.BoundPolicyEndpointAccess) (*PolicySnapshotKeyEndpointAccess, error) {
	if bound.EndpointAccessJSON == "" {
		return nil, nil
	}
	dec := json.NewDecoder(strings.NewReader(bound.EndpointAccessJSON))
	dec.DisallowUnknownFields()
	var spec resourcepolicy.EndpointAccessSpec
	if err := dec.Decode(&spec); err != nil {
		return nil, fmt.Errorf("decode bound policy endpoint_access for %s: %w", bound.PolicyID, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("decode bound policy endpoint_access for %s: trailing data", bound.PolicyID)
	}
	if err := spec.Validate(); err != nil {
		return nil, fmt.Errorf("invalid bound policy endpoint_access for %s: %w", bound.PolicyID, err)
	}
	out := &PolicySnapshotKeyEndpointAccess{
		PolicyID:                   bound.PolicyID,
		PolicyRevision:             bound.PolicyRevision,
		RuleID:                     string(spec.RuleID),
		Mode:                       string(spec.Mode),
		DenyUngovernedSpecialPaths: spec.DenyUngovernedSpecialPaths,
	}
	if len(spec.Protocols) > 0 {
		out.Protocols = make([]string, len(spec.Protocols))
		copy(out.Protocols, spec.Protocols)
	}
	if len(spec.Endpoints) > 0 {
		out.Endpoints = make([]string, len(spec.Endpoints))
		copy(out.Endpoints, spec.Endpoints)
	}
	return out, nil
}

func toSnapshotScheduleWindows(windows []resourcepolicy.ScheduleWindowSpec) []PolicySnapshotScheduleWindow {
	out := make([]PolicySnapshotScheduleWindow, len(windows))
	for i, w := range windows {
		days := make([]int, len(w.Days))
		copy(days, w.Days)
		out[i] = PolicySnapshotScheduleWindow{
			Days:        days,
			StartMinute: w.StartMinute,
			EndMinute:   w.EndMinute,
		}
	}
	return out
}

func decodeSnapshotKeyScheduleAccess(bound repo.BoundPolicyScheduleAccess) (*PolicySnapshotKeyScheduleAccess, error) {
	if bound.ScheduleAccessJSON == "" {
		return nil, nil
	}
	dec := json.NewDecoder(strings.NewReader(bound.ScheduleAccessJSON))
	dec.DisallowUnknownFields()
	var spec resourcepolicy.ScheduleAccessSpec
	if err := dec.Decode(&spec); err != nil {
		return nil, fmt.Errorf("decode bound policy schedule_access for %s: %w", bound.PolicyID, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("decode bound policy schedule_access for %s: trailing data", bound.PolicyID)
	}
	if err := spec.Validate(); err != nil {
		return nil, fmt.Errorf("invalid bound policy schedule_access for %s: %w", bound.PolicyID, err)
	}
	return &PolicySnapshotKeyScheduleAccess{
		PolicyID:       bound.PolicyID,
		PolicyRevision: bound.PolicyRevision,
		RuleID:         string(spec.RuleID),
		Mode:           string(spec.Mode),
		Timezone:       spec.Timezone,
		Windows:        toSnapshotScheduleWindows(spec.Windows),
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
