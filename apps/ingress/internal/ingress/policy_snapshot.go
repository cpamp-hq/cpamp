package ingress

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	PolicySnapshotSchemaVersion       = 1
	PolicySnapshotPath                = "/internal/governance/policy-snapshot"
	HeaderClientKeyID                 = "X-CPAMP-Client-Key-ID"
	HeaderPolicyRevision              = "X-CPAMP-Policy-Revision"
	DefaultPolicySnapshotPollInterval  = 5 * time.Second
	DefaultPolicySnapshotQueryTimeout  = 2 * time.Second
	DefaultPolicyExpirySweepInterval   = 1 * time.Second

	KeyLifecycleActive  = "active"
	KeyLifecyclePaused  = "paused"
	KeyLifecycleExpired = "expired"
	KeyLifecycleRevoked = "revoked"

	// maxPolicySnapshotBytes is the hard 4 MiB wire-size budget matching Manager's
	// PolicySnapshotMaxBytes. Neither side silently truncates active policy keys:
	// oversized responses fail Refresh with ErrPolicySnapshotTooLarge (surfaced
	// via Diagnostics() / /internal/governance/status) and fail closed once no
	// valid unexpired snapshot remains until Manager's snapshot returns within
	// budget.
	maxPolicySnapshotBytes = 4 << 20
	maxPolicySnapshotTTLMs = int64(5 * time.Minute / time.Millisecond)
	maxPolicyClockSkewMs    = int64(60 * time.Second / time.Millisecond)
	internalHeaderPrefix    = "x-cpamp-"
	maxEvaluateStaleRetries = 4
)

// ErrPolicySnapshotTooLarge is returned when a policy snapshot payload exceeds maxPolicySnapshotBytes.
var ErrPolicySnapshotTooLarge = errors.New("policy snapshot payload_too_large")

// PolicyKeyEntry describes one governed client API key in a PolicySnapshot.
type PolicyKeyEntry struct {
	KeyID       string            `json:"keyId"`
	KeyDigest   string            `json:"keyDigest"`
	Lifecycle   string            `json:"lifecycle"`
	ExpiresAtMs int64             `json:"expiresAtMs"`
	Traffic     *KeyTrafficLimits `json:"traffic,omitempty"`
}

// PolicySnapshot is the immutable governance policy snapshot served by Manager.
type PolicySnapshot struct {
	SchemaVersion  int                  `json:"schemaVersion"`
	InstallationID string               `json:"installationId"`
	Generation     string               `json:"generation,omitempty"`
	Revision       int64                `json:"revision"`
	GeneratedAtMs  int64                `json:"generatedAtMs"`
	ExpiresAtMs    int64                `json:"expiresAtMs"`
	GlobalTraffic  *GlobalTrafficLimits `json:"globalTraffic,omitempty"`
	Keys           []PolicyKeyEntry     `json:"keys"`
}

// PolicyDecision is the result of evaluating a request against the active PolicySnapshot.
type PolicyDecision struct {
	Allowed                 bool
	StatusCode              int
	ErrorCode               string
	Message                 string
	RuleID                  string
	PolicyRevision          int64
	RetryAfterSeconds       int
	BodyLimit               int64
	BodyLimitRuleID         string
	BodyLimitPolicyRevision int64
	KeyID                   string
	KeyDigest               string
	Revision                int64
	Release                 func()
}

type compiledPolicySnapshot struct {
	snapshot   PolicySnapshot
	byDigest   map[string]PolicyKeyEntry
	appliedAt  time.Time
	scopeEpoch uint64
}

type policyScope struct {
	installationID string
	generation     string
}

// PolicyStore holds the active immutable PolicySnapshot behind an atomic.Pointer
// for lock-free hot-path evaluation and supports background polling from Manager.
type PolicyStore struct {
	fetch                  func(context.Context) (PolicySnapshot, error)
	expectedInstallationID func() string
	expectedGeneration     func() string
	pollInterval           time.Duration
	queryTimeout           time.Duration
	sweepInterval          time.Duration
	now                    func() time.Time
	failClosedOnEmpty      bool
	failClosedOnUnknown    bool
	trustedProxies         []netip.Prefix
	defaultGlobalTraffic   GlobalTrafficLimits
	limiter                *trafficLimiter

	boundScope      atomic.Pointer[policyScope]
	current         atomic.Pointer[compiledPolicySnapshot]
	applyMu            sync.Mutex
	scopeEpoch         uint64
	beforeApplyPublish func() // test hook between shard reconcile and s.current.Store
	hookMu             sync.RWMutex
	onRevoke           func([]string)
	onSweep            func()
	bgStarted          atomic.Bool
	refreshFailures    atomic.Uint64
	lastRefreshErr     atomic.Pointer[string]
}

// PolicyStoreOption configures a PolicyStore.
type PolicyStoreOption func(*PolicyStore)

// WithExpectedInstallationID binds the PolicyStore to a live installation ID.
func WithExpectedInstallationID(fn func() string) PolicyStoreOption {
	return func(s *PolicyStore) {
		s.expectedInstallationID = fn
	}
}

// WithExpectedGeneration binds the PolicyStore to a live runtime generation.
func WithExpectedGeneration(fn func() string) PolicyStoreOption {
	return func(s *PolicyStore) {
		s.expectedGeneration = fn
	}
}
// WithPolicyPollInterval sets the background refresh interval.
func WithPolicyPollInterval(d time.Duration) PolicyStoreOption {
	return func(s *PolicyStore) {
		if d > 0 {
			s.pollInterval = d
		}
	}
}

// WithPolicyQueryTimeout sets the per-fetch timeout.
func WithPolicyQueryTimeout(d time.Duration) PolicyStoreOption {
	return func(s *PolicyStore) {
		if d > 0 {
			s.queryTimeout = d
		}
	}
}

// WithPolicyFailClosedOnEmpty rejects requests when no snapshot has been loaded yet.
func WithPolicyFailClosedOnEmpty(failClosed bool) PolicyStoreOption {
	return func(s *PolicyStore) {
		s.failClosedOnEmpty = failClosed
	}
}

// WithPolicyFailClosedOnUnknown rejects requests with missing or unknown API keys.
func WithPolicyFailClosedOnUnknown(failClosed bool) PolicyStoreOption {
	return func(s *PolicyStore) {
		s.failClosedOnUnknown = failClosed
	}
}

// WithPolicyExpirySweepInterval sets the background expiration sweep interval.
func WithPolicyExpirySweepInterval(d time.Duration) PolicyStoreOption {
	return func(s *PolicyStore) {
		if d > 0 {
			s.sweepInterval = d
		}
	}
}

// WithTrustedProxies configures trusted reverse-proxy CIDRs or IP addresses used
// to resolve client IP addresses from X-Forwarded-For. When empty (the default),
// forwarding headers are never trusted and r.RemoteAddr is always used.
func WithTrustedProxies(cidrsOrIPs []string) PolicyStoreOption {
	return func(s *PolicyStore) {
		if len(cidrsOrIPs) == 0 {
			s.trustedProxies = nil
			return
		}
		parsed := make([]netip.Prefix, 0, len(cidrsOrIPs))
		for _, raw := range cidrsOrIPs {
			if p, err := parseTrustedProxyEntry(raw); err == nil {
				parsed = append(parsed, p)
			}
		}
		s.trustedProxies = parsed
	}
}

// WithDefaultGlobalTraffic configures fallback global traffic limits that are
// merged with snapshot globalTraffic by applying the stricter positive limit.
func WithDefaultGlobalTraffic(limits GlobalTrafficLimits) PolicyStoreOption {
	return func(s *PolicyStore) {
		s.defaultGlobalTraffic = sanitizeGlobalTrafficLimits(limits)
	}
}

// NewPolicyStore creates a PolicyStore backed by the given fetch function.
func NewPolicyStore(fetch func(context.Context) (PolicySnapshot, error), opts ...PolicyStoreOption) *PolicyStore {
	s := &PolicyStore{
		fetch:         fetch,
		pollInterval:  DefaultPolicySnapshotPollInterval,
		queryTimeout:  DefaultPolicySnapshotQueryTimeout,
		sweepInterval: DefaultPolicyExpirySweepInterval,
		now:           time.Now,
		limiter:       newTrafficLimiter(),
		scopeEpoch:    1,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

// NewManagerPolicyFetcher builds a fetcher that reads GET /internal/governance/policy-snapshot
// from the given Manager base URL.
func NewManagerPolicyFetcher(managerURL *url.URL, client *http.Client) func(context.Context) (PolicySnapshot, error) {
	if client == nil {
		client = &http.Client{Timeout: DefaultPolicySnapshotQueryTimeout}
	}
	endpoint := *managerURL
	endpoint.Path = strings.TrimRight(endpoint.Path, "/") + PolicySnapshotPath
	endpoint.RawPath = ""
	endpoint.RawQuery = ""
	endpoint.Fragment = ""
	target := endpoint.String()

	return func(ctx context.Context) (PolicySnapshot, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return PolicySnapshot{}, err
		}
		req.Header.Set("Accept", "application/json")
		res, err := client.Do(req)
		if err != nil {
			return PolicySnapshot{}, err
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return PolicySnapshot{}, fmt.Errorf("policy snapshot request returned status %d", res.StatusCode)
		}
		return DecodePolicySnapshot(res.Body)
	}
}

// DecodePolicySnapshot strictly decodes a PolicySnapshot JSON payload,
// rejecting oversized payloads, unknown fields, or trailing tokens.
func DecodePolicySnapshot(r io.Reader) (PolicySnapshot, error) {
	body, err := io.ReadAll(io.LimitReader(r, maxPolicySnapshotBytes+1))
	if err != nil {
		return PolicySnapshot{}, fmt.Errorf("read policy snapshot: %w", err)
	}
	if len(body) > maxPolicySnapshotBytes {
		return PolicySnapshot{}, fmt.Errorf("decode policy snapshot: %w (limit %d bytes)", ErrPolicySnapshotTooLarge, maxPolicySnapshotBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	var snap PolicySnapshot
	if err := dec.Decode(&snap); err != nil {
		return PolicySnapshot{}, fmt.Errorf("decode policy snapshot: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return PolicySnapshot{}, errors.New("decode policy snapshot: unexpected trailing data")
	}
	return snap, nil
}

// SetRevocationHook registers a callback invoked whenever Apply transitions
// keys to non-active states (paused, expired, revoked, or removed).
func (s *PolicyStore) SetRevocationHook(fn func(keyDigests []string)) {
	if s == nil {
		return
	}
	s.hookMu.Lock()
	s.onRevoke = fn
	s.hookMu.Unlock()
}

// SetExpirySweepHook registers a callback invoked periodically by Start to
// close connections whose snapshot or key has expired without a new Apply.
func (s *PolicyStore) SetExpirySweepHook(fn func()) {
	if s == nil {
		return
	}
	s.hookMu.Lock()
	s.onSweep = fn
	s.hookMu.Unlock()
}

// BindScope binds the PolicyStore to a specific (installationID, generation)
// runtime scope. When the scope changes from the previously bound scope or from
// the currently loaded snapshot's scope, it clears the loaded snapshot and
// resets the monotonic revision baseline for the new runtime generation.
func (s *PolicyStore) BindScope(installationID, generation string) {
	if s == nil {
		return
	}
	nextScope := policyScope{
		installationID: strings.TrimSpace(installationID),
		generation:     strings.TrimSpace(generation),
	}
	s.applyMu.Lock()
	defer s.applyMu.Unlock()
	if s.scopeEpoch == 0 {
		s.scopeEpoch = 1
	}
	prevScope := s.boundScope.Load()
	s.boundScope.Store(&nextScope)

	changed := false
	if prevScope != nil {
		changed = prevScope.installationID != nextScope.installationID || prevScope.generation != nextScope.generation
	}
	if prev := s.current.Load(); prev != nil {
		if (nextScope.installationID != "" && prev.snapshot.InstallationID != nextScope.installationID) ||
			(nextScope.generation != "" && prev.snapshot.Generation != nextScope.generation) {
			changed = true
		}
	}
	if changed {
		s.scopeEpoch++
		s.current.Store(nil)
		now := s.now()
		s.limiter.reconcileKeys(nil, s.scopeEpoch, 0, now)
		s.limiter.reconcileInvalidKeys(s.scopeEpoch, 0, 0, 0, now)
	}
}

func (s *PolicyStore) resolveExpectedScope() (installationID, generation string) {
	if s.expectedInstallationID != nil {
		installationID = strings.TrimSpace(s.expectedInstallationID())
	}
	if s.expectedGeneration != nil {
		generation = strings.TrimSpace(s.expectedGeneration())
	}
	if bound := s.boundScope.Load(); bound != nil {
		if installationID == "" {
			installationID = bound.installationID
		}
		if generation == "" {
			generation = bound.generation
		}
	}
	return installationID, generation
}

func (s *PolicyStore) syncExpectedScope() {
	if s == nil || (s.expectedInstallationID == nil && s.expectedGeneration == nil) {
		return
	}
	var inst, gen string
	if s.expectedInstallationID != nil {
		inst = strings.TrimSpace(s.expectedInstallationID())
	}
	if s.expectedGeneration != nil {
		gen = strings.TrimSpace(s.expectedGeneration())
	}
	if inst == "" && gen == "" {
		return
	}
	bound := s.boundScope.Load()
	if bound != nil && bound.installationID == inst && bound.generation == gen {
		return
	}
	s.BindScope(inst, gen)
}

// RefreshFailures returns the cumulative count of failed policy snapshot refresh attempts.
func (s *PolicyStore) RefreshFailures() uint64 {
	if s == nil {
		return 0
	}
	return s.refreshFailures.Load()
}

// LastRefreshError returns the error string from the most recent failed refresh attempt.
func (s *PolicyStore) LastRefreshError() string {
	if s == nil {
		return ""
	}
	if p := s.lastRefreshErr.Load(); p != nil {
		return *p
	}
	return ""
}

// PolicyDiagnostics describes the current governance policy store state for
// internal diagnostics.
type PolicyDiagnostics struct {
	Enabled                bool   `json:"enabled"`
	HasSnapshot            bool   `json:"hasSnapshot"`
	AppliedRevision        int64  `json:"appliedRevision"`
	InstallationID         string `json:"installationId"`
	Generation             string `json:"generation"`
	ExpiresAtMs            int64  `json:"expiresAtMs"`
	SnapshotExpired        bool   `json:"snapshotExpired"`
	ScopeMismatch          bool   `json:"scopeMismatch"`
	RefreshFailures        uint64 `json:"refreshFailures"`
	LastRefreshError       string `json:"lastRefreshError"`
	ActiveInFlight         int64  `json:"activeInFlight"`
	RejectedRateLimit      uint64 `json:"rejectedRateLimit"`
	RejectedConcurrency    uint64 `json:"rejectedConcurrency"`
	RejectedBodyTooLarge   uint64 `json:"rejectedBodyTooLarge"`
	RejectedInvalidKeyRate uint64 `json:"rejectedInvalidKeyRate"`
	RejectedCapacity       uint64 `json:"rejectedCapacity"`
	TrackedKeys            int64  `json:"trackedKeys"`
	TrackedInvalidIPs      int64  `json:"trackedInvalidIPs"`
}

// Diagnostics returns a lock-free snapshot of the policy store's current status.
func (s *PolicyStore) Diagnostics() PolicyDiagnostics {
	if s == nil {
		return PolicyDiagnostics{Enabled: false}
	}
	diag := PolicyDiagnostics{
		Enabled:          true,
		RefreshFailures:  s.RefreshFailures(),
		LastRefreshError: s.LastRefreshError(),
	}
	if s.limiter != nil {
		diag.ActiveInFlight = s.limiter.activeInFlight.Load()
		diag.RejectedRateLimit = s.limiter.rejectedRateLimit.Load()
		diag.RejectedConcurrency = s.limiter.rejectedConcurrency.Load()
		diag.RejectedBodyTooLarge = s.limiter.rejectedBodyTooLarge.Load()
		diag.RejectedInvalidKeyRate = s.limiter.rejectedInvalidKeyRate.Load()
		diag.RejectedCapacity = s.limiter.rejectedCapacity.Load()
		diag.TrackedKeys = s.limiter.trackedKeys.Load()
		diag.TrackedInvalidIPs = s.limiter.trackedInvalidIPs.Load()
	}
	if compiled := s.current.Load(); compiled != nil {
		nowMs := s.now().UnixMilli()
		diag.HasSnapshot = true
		diag.AppliedRevision = compiled.snapshot.Revision
		diag.InstallationID = compiled.snapshot.InstallationID
		diag.Generation = compiled.snapshot.Generation
		diag.ExpiresAtMs = compiled.snapshot.ExpiresAtMs
		diag.SnapshotExpired = nowMs >= compiled.snapshot.ExpiresAtMs
		expectedInst, expectedGen := s.resolveExpectedScope()
		if (expectedInst != "" && compiled.snapshot.InstallationID != expectedInst) ||
			(expectedGen != "" && compiled.snapshot.Generation != expectedGen) {
			diag.ScopeMismatch = true
		}
	}
	return diag
}

func (s *PolicyStore) recordRefreshFailure(err error) {
	if s == nil || err == nil {
		return
	}
	s.refreshFailures.Add(1)
	msg := err.Error()
	s.lastRefreshErr.Store(&msg)
}

// Snapshot returns a defensive copy of the currently loaded PolicySnapshot, if any.
func (s *PolicyStore) Snapshot() (PolicySnapshot, bool) {
	if s == nil {
		return PolicySnapshot{}, false
	}
	compiled := s.current.Load()
	if compiled == nil {
		return PolicySnapshot{}, false
	}
	snap := compiled.snapshot
	if snap.GlobalTraffic != nil {
		gt := *snap.GlobalTraffic
		snap.GlobalTraffic = &gt
	}
	snap.Keys = slices.Clone(snap.Keys)
	for i := range snap.Keys {
		if snap.Keys[i].Traffic != nil {
			t := *snap.Keys[i].Traffic
			snap.Keys[i].Traffic = &t
		}
	}
	return snap, true
}

// Apply validates and atomically installs a new PolicySnapshot.
// It rejects unknown schema versions, empty/mismatched installation IDs,
// non-positive or regressive revisions, and malformed key entries.
//
// Linearization boundary: under s.applyMu, reconcileKeys and reconcileInvalidKeys
// advance each state owner's appliedRevision (shard[i] and invalidIPs, plus
// l.appliedRevision for keyless traffic) to Rev N BEFORE s.current.Store publishes
// Rev N. Any request acquiring a shard/invalidIPs mutex before that owner's
// reconcile runs strictly under < N and is settled by Apply(N); any request
// arriving after with snapshot revision < N performs zero mutation, returns
// staleRevision, fences on s.applyMu, and re-evaluates against >= N.
func (s *PolicyStore) Apply(snap PolicySnapshot) error {
	if s == nil {
		return errors.New("policy store is nil")
	}
	if snap.SchemaVersion != PolicySnapshotSchemaVersion {
		return fmt.Errorf("unsupported policy snapshot schemaVersion %d", snap.SchemaVersion)
	}
	snap.InstallationID = strings.TrimSpace(snap.InstallationID)
	snap.Generation = strings.TrimSpace(snap.Generation)
	if snap.InstallationID == "" {
		return errors.New("policy snapshot missing installationId")
	}
	if snap.Revision <= 0 {
		return fmt.Errorf("invalid policy snapshot revision %d", snap.Revision)
	}
	if snap.GlobalTraffic != nil {
		if err := ValidateGlobalTrafficLimits(*snap.GlobalTraffic); err != nil {
			return fmt.Errorf("policy snapshot invalid globalTraffic: %w", err)
		}
		if snap.GlobalTraffic.IsZero() {
			snap.GlobalTraffic = nil
		} else {
			gt := *snap.GlobalTraffic
			snap.GlobalTraffic = &gt
		}
	}
	// Stateless key entry validation before acquiring applyMu.
	keysCopy := make([]PolicyKeyEntry, len(snap.Keys))
	byDigest := make(map[string]PolicyKeyEntry, len(snap.Keys))
	keyConfigs := make(map[string]keyRPMConfig, len(snap.Keys))
	activeKeyIDs := make(map[string]bool, len(snap.Keys))
	for i, entry := range snap.Keys {
		entry.KeyID = strings.TrimSpace(entry.KeyID)
		entry.Lifecycle = strings.ToLower(strings.TrimSpace(entry.Lifecycle))
		if entry.KeyID == "" {
			return fmt.Errorf("policy snapshot key at index %d missing keyId", i)
		}
		if !isValidKeyDigest(entry.KeyDigest) {
			return fmt.Errorf("policy snapshot key %q has invalid keyDigest", entry.KeyID)
		}
		if entry.ExpiresAtMs < 0 {
			return fmt.Errorf("policy snapshot key %q has negative expiresAtMs %d", entry.KeyID, entry.ExpiresAtMs)
		}
		if !isValidKeyLifecycle(entry.Lifecycle) {
			return fmt.Errorf("policy snapshot key %q has invalid lifecycle %q", entry.KeyID, entry.Lifecycle)
		}
		if entry.Traffic != nil {
			t := *entry.Traffic
			t.PolicyID = strings.TrimSpace(t.PolicyID)
			t.RPMRuleID = strings.TrimSpace(t.RPMRuleID)
			t.ConcurrencyRuleID = strings.TrimSpace(t.ConcurrencyRuleID)
			t.BodySizeRuleID = strings.TrimSpace(t.BodySizeRuleID)
			if err := validateKeyTrafficLimits(entry.KeyID, t); err != nil {
				return err
			}
			if t.IsZero() {
				entry.Traffic = nil
			} else {
				entry.Traffic = &t
			}
		}
		if _, dup := byDigest[entry.KeyDigest]; dup {
			return fmt.Errorf("policy snapshot contains duplicate keyDigest for key %q", entry.KeyID)
		}
		var rpmCfg keyRPMConfig
		if entry.Traffic != nil && entry.Traffic.RPM > 0 {
			rpmCfg = keyRPMConfig{
				rpm:   entry.Traffic.RPM,
				burst: entry.Traffic.Burst,
			}
		}
		if entry.Lifecycle == KeyLifecycleActive {
			activeKeyIDs[entry.KeyID] = true
			keyConfigs[entry.KeyID] = rpmCfg
		} else if !activeKeyIDs[entry.KeyID] {
			if prevCfg, exists := keyConfigs[entry.KeyID]; !exists || (prevCfg.rpm <= 0 && rpmCfg.rpm > 0) {
				keyConfigs[entry.KeyID] = rpmCfg
			}
		}
		keysCopy[i] = entry
		byDigest[entry.KeyDigest] = entry
	}
	snap.Keys = keysCopy
	s.applyMu.Lock()
	now := s.now()
	nowMs := now.UnixMilli()
	if snap.GeneratedAtMs <= 0 || snap.ExpiresAtMs <= snap.GeneratedAtMs {
		s.applyMu.Unlock()
		return errors.New("policy snapshot has invalid timestamps")
	}
	if snap.ExpiresAtMs <= nowMs {
		s.applyMu.Unlock()
		return fmt.Errorf("policy snapshot already expired (expiresAtMs=%d, now=%d)", snap.ExpiresAtMs, nowMs)
	}
	if snap.GeneratedAtMs > nowMs+maxPolicyClockSkewMs {
		s.applyMu.Unlock()
		return fmt.Errorf("policy snapshot generatedAtMs %d is too far in the future (now=%d)", snap.GeneratedAtMs, nowMs)
	}
	if snap.ExpiresAtMs-snap.GeneratedAtMs > maxPolicySnapshotTTLMs {
		s.applyMu.Unlock()
		return fmt.Errorf("policy snapshot validity window %dms exceeds maximum %dms", snap.ExpiresAtMs-snap.GeneratedAtMs, maxPolicySnapshotTTLMs)
	}
	if snap.ExpiresAtMs-nowMs > maxPolicySnapshotTTLMs {
		s.applyMu.Unlock()
		return fmt.Errorf("policy snapshot remaining validity %dms exceeds maximum %dms", snap.ExpiresAtMs-nowMs, maxPolicySnapshotTTLMs)
	}
	expectedInst, expectedGen := s.resolveExpectedScope()
	if expectedInst != "" && snap.InstallationID != expectedInst {
		s.applyMu.Unlock()
		return fmt.Errorf("policy snapshot installationId %q does not match expected %q", snap.InstallationID, expectedInst)
	}
	if expectedGen != "" && snap.Generation != expectedGen {
		s.applyMu.Unlock()
		return fmt.Errorf("policy snapshot generation %q does not match expected %q", snap.Generation, expectedGen)
	}
	prev := s.current.Load()
	if prev != nil {
		if snap.InstallationID != prev.snapshot.InstallationID {
			s.applyMu.Unlock()
			return fmt.Errorf("policy snapshot installationId %q does not match current %q", snap.InstallationID, prev.snapshot.InstallationID)
		}
		if snap.Generation != prev.snapshot.Generation {
			s.applyMu.Unlock()
			return fmt.Errorf("policy snapshot generation %q does not match current %q", snap.Generation, prev.snapshot.Generation)
		}
		if snap.Revision < prev.snapshot.Revision {
			s.applyMu.Unlock()
			return fmt.Errorf("policy snapshot revision %d is older than current %d", snap.Revision, prev.snapshot.Revision)
		}
		if snap.Revision == prev.snapshot.Revision && snap.GeneratedAtMs < prev.snapshot.GeneratedAtMs {
			s.applyMu.Unlock()
			return fmt.Errorf("policy snapshot generatedAtMs %d regressed for revision %d (current %d)", snap.GeneratedAtMs, snap.Revision, prev.snapshot.GeneratedAtMs)
		}
	}
	if s.scopeEpoch == 0 {
		s.scopeEpoch = 1
	}
	epoch := s.scopeEpoch
	globalLimits := mergeGlobalTrafficLimits(s.defaultGlobalTraffic, snap.GlobalTraffic)
	next := &compiledPolicySnapshot{
		snapshot:   snap,
		byDigest:   byDigest,
		appliedAt:  now,
		scopeEpoch: epoch,
	}
	s.limiter.reconcileKeys(keyConfigs, epoch, uint64(snap.Revision), now)
	s.limiter.reconcileInvalidKeys(epoch, globalLimits.InvalidKeyRPM, globalLimits.InvalidKeyBurst, uint64(snap.Revision), now)
	if s.beforeApplyPublish != nil {
		s.beforeApplyPublish()
	}
	s.current.Store(next)
	revoked := collectRevokedDigests(prev, next, nowMs)
	s.applyMu.Unlock()
	if len(revoked) > 0 {
		s.hookMu.RLock()
		hook := s.onRevoke
		s.hookMu.RUnlock()
		if hook != nil {
			hook(revoked)
		}
	}
	return nil
}

// Refresh fetches one snapshot from the configured fetcher and applies it.
func (s *PolicyStore) Refresh(ctx context.Context) error {
	if s == nil || s.fetch == nil {
		err := errors.New("policy store fetcher not configured")
		s.recordRefreshFailure(err)
		return err
	}
	s.syncExpectedScope()
	queryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.queryTimeout)
	defer cancel()
	snap, err := s.fetch(queryCtx)
	if err != nil {
		s.recordRefreshFailure(err)
		return err
	}
	s.syncExpectedScope()
	if err := s.Apply(snap); err != nil {
		s.recordRefreshFailure(err)
		return err
	}
	s.lastRefreshErr.Store(nil)
	return nil
}

// Start launches a background polling loop that fetches and applies policy
// snapshots until ctx is cancelled.
func (s *PolicyStore) Start(ctx context.Context) {
	if s == nil {
		return
	}
	if !s.bgStarted.CompareAndSwap(false, true) {
		return
	}
	if s.fetch != nil {
		interval := s.pollInterval
		if interval <= 0 {
			interval = DefaultPolicySnapshotPollInterval
		}
		go func() {
			_ = s.Refresh(ctx)
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					_ = s.Refresh(ctx)
				}
			}
		}()
	}
	sweepInterval := s.sweepInterval
	if sweepInterval <= 0 {
		sweepInterval = DefaultPolicyExpirySweepInterval
	}
	go func() {
		ticker := time.NewTicker(sweepInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.hookMu.RLock()
				sweep := s.onSweep
				s.hookMu.RUnlock()
				if sweep != nil {
					sweep()
				}
				s.limiter.maybeSweepIdle(s.now())
			}
		}
	}()
}

// IsDigestActive reports whether the given key digest is currently permitted
// under the active PolicySnapshot. It returns false when the snapshot is
// missing (if failClosedOnEmpty), mismatched, or expired, or when the key
// entry is paused/revoked/expired or missing (when requireKnown or failClosedOnUnknown).
func (s *PolicyStore) IsDigestActive(digest string, requireKnown bool) bool {
	if s == nil {
		return true
	}
	compiled := s.current.Load()
	if compiled == nil {
		return !s.failClosedOnEmpty
	}
	expectedInst, expectedGen := s.resolveExpectedScope()
	if expectedInst != "" && compiled.snapshot.InstallationID != expectedInst {
		return false
	}
	if expectedGen != "" && compiled.snapshot.Generation != expectedGen {
		return false
	}
	nowMs := s.now().UnixMilli()
	if nowMs >= compiled.snapshot.ExpiresAtMs {
		return false
	}
	entry, ok := compiled.byDigest[digest]
	if !ok {
		return !requireKnown && !s.failClosedOnUnknown
	}
	return isEntryActiveAt(entry, nowMs)
}

// EvaluateRequest evaluates an incoming inference request against the active
// PolicySnapshot using a lock-free atomic read on the fast path.
//
// Linearization boundary: each shard (and invalidIPs) linearizes snapshot
// Rev N at reconcileKeys/reconcileConfig advancing owner appliedRevision under
// that owner's mutex. Requests seeing snapshotRevision < owner appliedRevision
// perform zero state mutation, fence on s.applyMu until the in-progress Apply
// finishes publishing s.current, and reload >= N (bounded by
// maxEvaluateStaleRetries, failing closed with 503 policy_snapshot_stale).
func (s *PolicyStore) EvaluateRequest(r *http.Request) PolicyDecision {
	if s == nil {
		return PolicyDecision{Allowed: true}
	}
	for attempt := range maxEvaluateStaleRetries {
		decision, staleRevision := s.evaluateRequestOnce(r)
		if !staleRevision {
			return decision
		}
		if attempt+1 < maxEvaluateStaleRetries {
			// Fence on applyMu until any in-progress Apply / BindScope publishes s.current.
			s.applyMu.Lock()
			s.applyMu.Unlock()
		}
	}
	return PolicyDecision{
		Allowed:    false,
		StatusCode: http.StatusServiceUnavailable,
		ErrorCode:  "policy_snapshot_stale",
		Message:    "governance policy snapshot updating; retry",
	}
}

func (s *PolicyStore) evaluateRequestOnce(r *http.Request) (PolicyDecision, bool) {
	compiled := s.current.Load()
	if compiled == nil {
		if s.failClosedOnEmpty {
			return PolicyDecision{
				Allowed:    false,
				StatusCode: http.StatusServiceUnavailable,
				ErrorCode:  "policy_snapshot_unavailable",
				Message:    "governance policy snapshot unavailable",
			}, false
		}
		return s.admitTraffic(r, s.defaultGlobalTraffic, "", "", nil, 0, 0, time.Time{}, s.now())
	}
	expectedInst, expectedGen := s.resolveExpectedScope()
	if expectedInst != "" && compiled.snapshot.InstallationID != expectedInst {
		return PolicyDecision{
			Allowed:    false,
			StatusCode: http.StatusServiceUnavailable,
			ErrorCode:  "policy_installation_mismatch",
			Message:    "governance policy snapshot installation mismatch",
		}, false
	}
	if expectedGen != "" && compiled.snapshot.Generation != expectedGen {
		return PolicyDecision{
			Allowed:    false,
			StatusCode: http.StatusServiceUnavailable,
			ErrorCode:  "policy_generation_mismatch",
			Message:    "governance policy snapshot generation mismatch",
		}, false
	}
	now := s.now()
	nowMs := now.UnixMilli()
	if nowMs >= compiled.snapshot.ExpiresAtMs {
		return PolicyDecision{
			Allowed:    false,
			StatusCode: http.StatusServiceUnavailable,
			ErrorCode:  "policy_snapshot_expired",
			Message:    "governance policy snapshot has expired",
		}, false
	}
	globalLimits := mergeGlobalTrafficLimits(s.defaultGlobalTraffic, compiled.snapshot.GlobalTraffic)

	rawKey, ambiguous := ExtractClientAPIKeyStrict(r)
	if ambiguous {
		return s.rejectInvalidKey(r, globalLimits, compiled.scopeEpoch, compiled.snapshot.Revision, compiled.appliedAt, now, PolicyDecision{
			Allowed:    false,
			StatusCode: http.StatusUnauthorized,
			ErrorCode:  "client_key_ambiguous",
			Message:    "conflicting API key credentials provided",
		})
	}
	if rawKey == "" {
		if s.failClosedOnUnknown || s.failClosedOnEmpty {
			return PolicyDecision{
				Allowed:    false,
				StatusCode: http.StatusUnauthorized,
				ErrorCode:  "client_key_missing",
				Message:    "API key is required",
			}, false
		}
		return s.admitTraffic(r, globalLimits, "", "", nil, compiled.scopeEpoch, compiled.snapshot.Revision, compiled.appliedAt, now)
	}
	digest := HashAPIKey(rawKey)
	entry, ok := compiled.byDigest[digest]
	if !ok {
		if s.failClosedOnUnknown {
			return s.rejectInvalidKey(r, globalLimits, compiled.scopeEpoch, compiled.snapshot.Revision, compiled.appliedAt, now, PolicyDecision{
				Allowed:    false,
				StatusCode: http.StatusUnauthorized,
				ErrorCode:  "client_key_unknown",
				Message:    "API key is not recognized",
			})
		}
		return s.admitTraffic(r, globalLimits, "", digest, nil, compiled.scopeEpoch, compiled.snapshot.Revision, compiled.appliedAt, now)
	}
	switch entry.Lifecycle {
	case KeyLifecyclePaused:
		return PolicyDecision{
			Allowed:    false,
			StatusCode: http.StatusForbidden,
			ErrorCode:  "client_key_paused",
			Message:    "API key is paused",
		}, false
	case KeyLifecycleRevoked:
		return s.rejectInvalidKey(r, globalLimits, compiled.scopeEpoch, compiled.snapshot.Revision, compiled.appliedAt, now, PolicyDecision{
			Allowed:    false,
			StatusCode: http.StatusForbidden,
			ErrorCode:  "client_key_revoked",
			Message:    "API key is revoked",
		})
	case KeyLifecycleExpired:
		return PolicyDecision{
			Allowed:    false,
			StatusCode: http.StatusForbidden,
			ErrorCode:  "client_key_expired",
			Message:    "API key has expired",
		}, false
	case KeyLifecycleActive:
		if entry.ExpiresAtMs > 0 && nowMs >= entry.ExpiresAtMs {
			return PolicyDecision{
				Allowed:    false,
				StatusCode: http.StatusForbidden,
				ErrorCode:  "client_key_expired",
				Message:    "API key has expired",
			}, false
		}
		return s.admitTraffic(r, globalLimits, entry.KeyID, digest, entry.Traffic, compiled.scopeEpoch, compiled.snapshot.Revision, compiled.appliedAt, now)
	default:
		return PolicyDecision{
			Allowed:    false,
			StatusCode: http.StatusForbidden,
			ErrorCode:  "client_key_denied",
			Message:    "API key is not active",
		}, false
	}
}

func (s *PolicyStore) rejectInvalidKey(
	r *http.Request,
	globalLimits GlobalTrafficLimits,
	scopeEpoch uint64,
	snapshotRevision int64,
	snapshotAppliedAt time.Time,
	now time.Time,
	base PolicyDecision,
) (PolicyDecision, bool) {
	if s.limiter != nil && globalLimits.InvalidKeyRPM > 0 {
		clientIP := ResolveClientIP(r, s.trustedProxies)
		var rev uint64
		if snapshotRevision > 0 {
			rev = uint64(snapshotRevision)
		}
		allowed, retryAfter, staleRevision := s.limiter.recordInvalidKey(
			clientIP,
			globalLimits.InvalidKeyRPM,
			globalLimits.InvalidKeyBurst,
			scopeEpoch,
			rev,
			snapshotAppliedAt,
			now,
		)
		if staleRevision {
			return PolicyDecision{}, true
		}
		if !allowed {
			return PolicyDecision{
				Allowed:           false,
				StatusCode:        http.StatusTooManyRequests,
				ErrorCode:         "invalid_key_rate_limited",
				Message:           "too many invalid API key attempts",
				RetryAfterSeconds: retryAfter,
			}, false
		}
	}
	return base, false
}

func (s *PolicyStore) admitTraffic(
	r *http.Request,
	globalLimits GlobalTrafficLimits,
	keyID string,
	keyDigest string,
	keyTraffic *KeyTrafficLimits,
	scopeEpoch uint64,
	snapshotRevision int64,
	snapshotAppliedAt time.Time,
	now time.Time,
) (PolicyDecision, bool) {
	bodyLimit, bodyRuleID, bodyPolicyRev := effectiveBodyLimit(globalLimits.MaxRequestBodyBytes, keyTraffic)
	if bodyLimit > 0 && r != nil && r.ContentLength > bodyLimit {
		s.recordBodyTooLarge()
		return PolicyDecision{
			Allowed:        false,
			StatusCode:     http.StatusRequestEntityTooLarge,
			ErrorCode:      "request_body_too_large",
			Message:        "request body exceeds configured limit",
			RuleID:         bodyRuleID,
			PolicyRevision: bodyPolicyRev,
			KeyID:          keyID,
			KeyDigest:      keyDigest,
			Revision:       snapshotRevision,
		}, false
	}

	var release func()
	if s.limiter != nil {
		var rev uint64
		if snapshotRevision > 0 {
			rev = uint64(snapshotRevision)
		}
		res := s.limiter.acquire(keyID, globalLimits.MaxConcurrentRequests, keyTraffic, scopeEpoch, rev, snapshotAppliedAt, now)
		if res.staleRevision {
			return PolicyDecision{}, true
		}
		if !res.allowed {
			return PolicyDecision{
				Allowed:           false,
				StatusCode:        res.statusCode,
				ErrorCode:         res.errorCode,
				Message:           res.message,
				RuleID:            res.ruleID,
				PolicyRevision:    res.policyRevision,
				RetryAfterSeconds: res.retryAfterSeconds,
				KeyID:             keyID,
				KeyDigest:         keyDigest,
				Revision:          snapshotRevision,
			}, false
		}
		release = res.release
	}

	return PolicyDecision{
		Allowed:                 true,
		BodyLimit:               bodyLimit,
		BodyLimitRuleID:         bodyRuleID,
		BodyLimitPolicyRevision: bodyPolicyRev,
		KeyID:                   keyID,
		KeyDigest:               keyDigest,
		Revision:                snapshotRevision,
		Release:                 release,
	}, false
}

func (s *PolicyStore) recordBodyTooLarge() {
	if s != nil && s.limiter != nil {
		s.limiter.recordBodyTooLarge()
	}
}

// ExtractClientAPIKey extracts the client API key from Authorization: Bearer <key>,
// X-Api-Key, x-goog-api-key, or query parameter key. It returns empty string if
// missing or if conflicting credentials are present.
func ExtractClientAPIKey(r *http.Request) string {
	key, ambiguous := ExtractClientAPIKeyStrict(r)
	if ambiguous {
		return ""
	}
	return key
}

// ExtractClientAPIKeyStrict extracts the client API key from all supported
// CPA authentication locations (Authorization: Bearer, X-Api-Key, x-goog-api-key,
// and query parameter key). If multiple locations supply different non-empty
// credentials, it returns ("", true).
func ExtractClientAPIKeyStrict(r *http.Request) (string, bool) {
	if r == nil {
		return "", false
	}
	var found string
	record := func(cand string) bool {
		cand = strings.TrimSpace(cand)
		if cand == "" {
			return true
		}
		if found == "" {
			found = cand
			return true
		}
		return cand == found
	}
	for _, auth := range r.Header.Values("Authorization") {
		auth = strings.TrimSpace(auth)
		if len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
			if !record(auth[7:]) {
				return "", true
			}
		}
	}
	for _, apiKey := range r.Header.Values("X-Api-Key") {
		if !record(apiKey) {
			return "", true
		}
	}
	for _, googKey := range r.Header.Values("X-Goog-Api-Key") {
		if !record(googKey) {
			return "", true
		}
	}
	if r.URL != nil {
		for _, qKey := range r.URL.Query()["key"] {
			if !record(qKey) {
				return "", true
			}
		}
	}
	return found, false
}

// HashAPIKey returns the lowercase SHA-256 hex digest of a raw API key secret.
func HashAPIKey(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

func isValidKeyLifecycle(lifecycle string) bool {
	switch lifecycle {
	case KeyLifecycleActive, KeyLifecyclePaused, KeyLifecycleExpired, KeyLifecycleRevoked:
		return true
	default:
		return false
	}
}

func isValidKeyDigest(digest string) bool {
	if len(digest) != 64 {
		return false
	}
	for i := range len(digest) {
		c := digest[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func isEntryActiveAt(entry PolicyKeyEntry, nowMs int64) bool {
	if entry.Lifecycle != KeyLifecycleActive {
		return false
	}
	if entry.ExpiresAtMs > 0 && nowMs >= entry.ExpiresAtMs {
		return false
	}
	return true
}

func collectRevokedDigests(prev, next *compiledPolicySnapshot, nowMs int64) []string {
	var revoked []string
	seen := make(map[string]struct{})
	for digest, entry := range next.byDigest {
		if !isEntryActiveAt(entry, nowMs) {
			revoked = append(revoked, digest)
			seen[digest] = struct{}{}
		}
	}
	if prev != nil {
		for digest := range prev.byDigest {
			if _, ok := next.byDigest[digest]; !ok {
				if _, dup := seen[digest]; !dup {
					revoked = append(revoked, digest)
				}
			}
		}
	}
	return revoked
}

func stripInternalIdentityHeaders(header http.Header) {
	for name := range header {
		if len(name) >= len(internalHeaderPrefix) && strings.EqualFold(name[:len(internalHeaderPrefix)], internalHeaderPrefix) {
			delete(header, name)
		}
	}
}

type policyErrorBody struct {
	Code           string `json:"code"`
	Message        string `json:"message"`
	RuleID         string `json:"ruleId,omitempty"`
	PolicyRevision int64  `json:"policyRevision,omitempty"`
}

type policyErrorEnvelope struct {
	Error policyErrorBody `json:"error"`
}

func writePolicyError(w http.ResponseWriter, decision PolicyDecision) {
	status := decision.StatusCode
	if status == 0 {
		status = http.StatusForbidden
	}
	if decision.RetryAfterSeconds > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(decision.RetryAfterSeconds))
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(policyErrorEnvelope{
		Error: policyErrorBody{
			Code:           decision.ErrorCode,
			Message:        decision.Message,
			RuleID:         decision.RuleID,
			PolicyRevision: decision.PolicyRevision,
		},
	})
}
