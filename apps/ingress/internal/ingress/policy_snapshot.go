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
	"net/url"
	"slices"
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
	maxPolicyClockSkewMs   = int64(60 * time.Second / time.Millisecond)
	internalHeaderPrefix   = "x-cpamp-"
)

// ErrPolicySnapshotTooLarge is returned when a policy snapshot payload exceeds maxPolicySnapshotBytes.
var ErrPolicySnapshotTooLarge = errors.New("policy snapshot payload_too_large")

// PolicyKeyEntry describes one governed client API key in a PolicySnapshot.
type PolicyKeyEntry struct {
	KeyID       string `json:"keyId"`
	KeyDigest   string `json:"keyDigest"`
	Lifecycle   string `json:"lifecycle"`
	ExpiresAtMs int64  `json:"expiresAtMs"`
}

// PolicySnapshot is the immutable governance policy snapshot served by Manager.
type PolicySnapshot struct {
	SchemaVersion  int              `json:"schemaVersion"`
	InstallationID string           `json:"installationId"`
	Generation     string           `json:"generation,omitempty"`
	Revision       int64            `json:"revision"`
	GeneratedAtMs  int64            `json:"generatedAtMs"`
	ExpiresAtMs    int64            `json:"expiresAtMs"`
	Keys           []PolicyKeyEntry `json:"keys"`
}

// PolicyDecision is the result of evaluating a request against the active PolicySnapshot.
type PolicyDecision struct {
	Allowed    bool
	StatusCode int
	ErrorCode  string
	Message    string
	KeyID      string
	KeyDigest  string
	Revision   int64
}

type compiledPolicySnapshot struct {
	snapshot PolicySnapshot
	byDigest map[string]PolicyKeyEntry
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

	boundScope atomic.Pointer[policyScope]
	current    atomic.Pointer[compiledPolicySnapshot]
	applyMu    sync.Mutex
	hookMu     sync.RWMutex
	onRevoke   func([]string)
	onSweep    func()
	bgStarted  atomic.Bool
	refreshFailures atomic.Uint64
	lastRefreshErr  atomic.Pointer[string]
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

// NewPolicyStore creates a PolicyStore backed by the given fetch function.
func NewPolicyStore(fetch func(context.Context) (PolicySnapshot, error), opts ...PolicyStoreOption) *PolicyStore {
	s := &PolicyStore{
		fetch:         fetch,
		pollInterval:  DefaultPolicySnapshotPollInterval,
		queryTimeout:  DefaultPolicySnapshotQueryTimeout,
		sweepInterval: DefaultPolicyExpirySweepInterval,
		now:           time.Now,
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
		s.current.Store(nil)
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
	Enabled          bool   `json:"enabled"`
	HasSnapshot      bool   `json:"hasSnapshot"`
	AppliedRevision  int64  `json:"appliedRevision"`
	InstallationID   string `json:"installationId"`
	Generation       string `json:"generation"`
	ExpiresAtMs      int64  `json:"expiresAtMs"`
	SnapshotExpired  bool   `json:"snapshotExpired"`
	ScopeMismatch    bool   `json:"scopeMismatch"`
	RefreshFailures  uint64 `json:"refreshFailures"`
	LastRefreshError string `json:"lastRefreshError"`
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
	snap.Keys = slices.Clone(snap.Keys)
	return snap, true
}

// Apply validates and atomically installs a new PolicySnapshot.
// It rejects unknown schema versions, empty/mismatched installation IDs,
// non-positive or regressive revisions, and malformed key entries.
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
	// Stateless key entry validation before acquiring applyMu.
	keysCopy := make([]PolicyKeyEntry, len(snap.Keys))
	byDigest := make(map[string]PolicyKeyEntry, len(snap.Keys))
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
		if _, dup := byDigest[entry.KeyDigest]; dup {
			return fmt.Errorf("policy snapshot contains duplicate keyDigest for key %q", entry.KeyID)
		}
		keysCopy[i] = entry
		byDigest[entry.KeyDigest] = entry
	}
	snap.Keys = keysCopy

	s.applyMu.Lock()
	nowMs := s.now().UnixMilli()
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
	next := &compiledPolicySnapshot{
		snapshot: snap,
		byDigest: byDigest,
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
// PolicySnapshot using a lock-free atomic read.
func (s *PolicyStore) EvaluateRequest(r *http.Request) PolicyDecision {
	if s == nil {
		return PolicyDecision{Allowed: true}
	}
	compiled := s.current.Load()
	if compiled == nil {
		if s.failClosedOnEmpty {
			return PolicyDecision{
				Allowed:    false,
				StatusCode: http.StatusServiceUnavailable,
				ErrorCode:  "policy_snapshot_unavailable",
				Message:    "governance policy snapshot unavailable",
			}
		}
		return PolicyDecision{Allowed: true}
	}
	expectedInst, expectedGen := s.resolveExpectedScope()
	if expectedInst != "" && compiled.snapshot.InstallationID != expectedInst {
		return PolicyDecision{
			Allowed:    false,
			StatusCode: http.StatusServiceUnavailable,
			ErrorCode:  "policy_installation_mismatch",
			Message:    "governance policy snapshot installation mismatch",
		}
	}
	if expectedGen != "" && compiled.snapshot.Generation != expectedGen {
		return PolicyDecision{
			Allowed:    false,
			StatusCode: http.StatusServiceUnavailable,
			ErrorCode:  "policy_generation_mismatch",
			Message:    "governance policy snapshot generation mismatch",
		}
	}
	nowMs := s.now().UnixMilli()
	if nowMs >= compiled.snapshot.ExpiresAtMs {
		return PolicyDecision{
			Allowed:    false,
			StatusCode: http.StatusServiceUnavailable,
			ErrorCode:  "policy_snapshot_expired",
			Message:    "governance policy snapshot has expired",
		}
	}
	rawKey, ambiguous := ExtractClientAPIKeyStrict(r)
	if ambiguous {
		return PolicyDecision{
			Allowed:    false,
			StatusCode: http.StatusUnauthorized,
			ErrorCode:  "client_key_ambiguous",
			Message:    "conflicting API key credentials provided",
		}
	}
	if rawKey == "" {
		if s.failClosedOnUnknown || s.failClosedOnEmpty {
			return PolicyDecision{
				Allowed:    false,
				StatusCode: http.StatusUnauthorized,
				ErrorCode:  "client_key_missing",
				Message:    "API key is required",
			}
		}
		return PolicyDecision{Allowed: true}
	}
	digest := HashAPIKey(rawKey)
	entry, ok := compiled.byDigest[digest]
	if !ok {
		if s.failClosedOnUnknown {
			return PolicyDecision{
				Allowed:    false,
				StatusCode: http.StatusUnauthorized,
				ErrorCode:  "client_key_unknown",
				Message:    "API key is not recognized",
			}
		}
		return PolicyDecision{Allowed: true, KeyDigest: digest}
	}
	switch entry.Lifecycle {
	case KeyLifecyclePaused:
		return PolicyDecision{
			Allowed:    false,
			StatusCode: http.StatusForbidden,
			ErrorCode:  "client_key_paused",
			Message:    "API key is paused",
		}
	case KeyLifecycleRevoked:
		return PolicyDecision{
			Allowed:    false,
			StatusCode: http.StatusForbidden,
			ErrorCode:  "client_key_revoked",
			Message:    "API key is revoked",
		}
	case KeyLifecycleExpired:
		return PolicyDecision{
			Allowed:    false,
			StatusCode: http.StatusForbidden,
			ErrorCode:  "client_key_expired",
			Message:    "API key has expired",
		}
	case KeyLifecycleActive:
		if entry.ExpiresAtMs > 0 && nowMs >= entry.ExpiresAtMs {
			return PolicyDecision{
				Allowed:    false,
				StatusCode: http.StatusForbidden,
				ErrorCode:  "client_key_expired",
				Message:    "API key has expired",
			}
		}
		return PolicyDecision{
			Allowed:   true,
			KeyID:     entry.KeyID,
			KeyDigest: digest,
			Revision:  compiled.snapshot.Revision,
		}
	default:
		return PolicyDecision{
			Allowed:    false,
			StatusCode: http.StatusForbidden,
			ErrorCode:  "client_key_denied",
			Message:    "API key is not active",
		}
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

func writePolicyError(w http.ResponseWriter, decision PolicyDecision) {
	status := decision.StatusCode
	if status == 0 {
		status = http.StatusForbidden
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]string{
			"code":    decision.ErrorCode,
			"message": decision.Message,
		},
	})
}
