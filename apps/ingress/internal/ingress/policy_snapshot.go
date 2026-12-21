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
	LegacyPolicySnapshotSchemaVersion = 1
	PolicySnapshotSchemaVersionV2     = 2
	PolicySnapshotSchemaVersionV3     = 3
	PolicySnapshotSchemaVersion       = 4
	MaxPoolsPerKey                    = 8
	PolicySnapshotPath                = "/internal/governance/policy-snapshot"
	HeaderClientKeyID                 = "X-CPAMP-Client-Key-ID"
	HeaderPolicyRevision              = "X-CPAMP-Policy-Revision"
	DefaultPolicySnapshotPollInterval = 5 * time.Second
	DefaultPolicySnapshotQueryTimeout = 2 * time.Second
	DefaultPolicyExpirySweepInterval  = 1 * time.Second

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
	maxPolicySnapshotBytes  = 4 << 20
	maxPolicySnapshotTTLMs  = int64(5 * time.Minute / time.Millisecond)
	maxPolicyClockSkewMs    = int64(60 * time.Second / time.Millisecond)
	internalHeaderPrefix    = "x-cpamp-"
	maxEvaluateStaleRetries = 4
	autoRefreshCooldown     = 250 * time.Millisecond
)

// ErrPolicySnapshotTooLarge is returned when a policy snapshot payload exceeds maxPolicySnapshotBytes.
var ErrPolicySnapshotTooLarge = errors.New("policy snapshot payload_too_large")

// PolicySnapshotUsageWatermark carries Manager's usage freshness watermark metadata.
type PolicySnapshotUsageWatermark struct {
	State                string `json:"state"`
	Reason               string `json:"reason,omitempty"`
	EvaluatedAtMs        int64  `json:"evaluatedAtMs"`
	LastProcessedEventID int64  `json:"lastProcessedEventId,omitempty"`
	MaxEventID           int64  `json:"maxEventId,omitempty"`
	MaxFreshnessLagMs    int64  `json:"maxFreshnessLagMs,omitempty"`
}

// PolicySnapshotSharedPool describes a shared quota pool and its compiled rules/holds.
type PolicySnapshotSharedPool struct {
	PoolID       string                `json:"poolId"`
	PoolRevision int64                 `json:"poolRevision"`
	RequestQuota []KeyRequestQuotaRule `json:"requestQuota,omitempty"`
	SoftQuota    []SoftQuotaHoldSpec   `json:"softQuota,omitempty"`
}

// PolicyKeyEntry describes one governed client API key in a PolicySnapshot.
type PolicyKeyEntry struct {
	KeyID          string                 `json:"keyId"`
	KeyDigest      string                 `json:"keyDigest"`
	Lifecycle      string                 `json:"lifecycle"`
	ExpiresAtMs    int64                  `json:"expiresAtMs"`
	PoolIDs        []string               `json:"poolIds,omitempty"`
	IPAccess       *KeyIPAccessSpec       `json:"ipAccess,omitempty"`
	EndpointAccess *KeyEndpointAccessSpec `json:"endpointAccess,omitempty"`
	ScheduleAccess *KeyScheduleAccessSpec `json:"scheduleAccess,omitempty"`
	Traffic        *KeyTrafficLimits      `json:"traffic,omitempty"`
	RequestQuota   *KeyRequestQuotaSpec   `json:"requestQuota,omitempty"`
	SoftQuota      *KeySoftQuotaSpec      `json:"softQuota,omitempty"`
	ModelAccess    *KeyModelAccessSpec    `json:"modelAccess,omitempty"`
}

// PolicySnapshotDurableRetain carries the authoritative set of non-retired
// key IDs and policy/pool rule keys whose durable and runtime-local quota
// counters (including lifetime and first_use anchors) must be retained across
// temporary disables, pauses, or unbinds while allowing deleted/revoked
// entities to be reclaimed cleanly.
type PolicySnapshotDurableRetain struct {
	LiveKeyIDs         []string `json:"liveKeyIds,omitempty"`
	LivePolicyRuleKeys []string `json:"livePolicyRuleKeys,omitempty"`
	LivePoolRuleKeys   []string `json:"livePoolRuleKeys,omitempty"`
}

// PolicySnapshot is the immutable governance policy snapshot served by Manager.
type PolicySnapshot struct {
	SchemaVersion      int                           `json:"schemaVersion"`
	InstallationID     string                        `json:"installationId"`
	Generation         string                        `json:"generation,omitempty"`
	Revision           int64                         `json:"revision"`
	PublicationVersion int64                         `json:"publicationVersion,omitempty"`
	RestoreEpoch       uint64                        `json:"restoreEpoch,omitempty"`
	GeneratedAtMs      int64                         `json:"generatedAtMs"`
	ExpiresAtMs        int64                         `json:"expiresAtMs"`
	UsageWatermark     *PolicySnapshotUsageWatermark `json:"usageWatermark,omitempty"`
	GlobalAccess       *GlobalAccessLimits           `json:"globalAccess,omitempty"`
	GlobalTraffic      *GlobalTrafficLimits          `json:"globalTraffic,omitempty"`
	Pools              []PolicySnapshotSharedPool    `json:"pools,omitempty"`
	Keys               []PolicyKeyEntry              `json:"keys"`
	DurableRetain      *PolicySnapshotDurableRetain  `json:"durableRetain,omitempty"`
}

// PolicyDecision is the result of evaluating a request against the active PolicySnapshot.
type PolicyDecision struct {
	Allowed                 bool
	StatusCode              int
	ErrorCode               string
	Message                 string
	PoolID                  string
	RuleID                  string
	PolicyRevision          int64
	RetryAfterSeconds       int
	Durability              string
	QuotaLimit              *int64
	QuotaUsed               *int64
	WindowStartMs           int64
	WindowEndMs             int64
	RequestedModel          string
	BodyLimit               int64
	BodyLimitRuleID         string
	BodyLimitPolicyRevision int64
	KeyID                   string
	KeyDigest               string
	Revision                int64
	Release                 func()
	modelListFilter         *modelListFilterConfig
	validatedKey            string
}

type compiledKey = compiledKeyEntry

type compiledSharedPool struct {
	poolID            string
	poolRevision      int64
	requestQuota      []compiledQuotaRule
	softQuota         []compiledSoftQuotaHold
	hasDurableQuota   bool
	hasModelHardQuota bool
	hasModelSoftQuota bool
}

type compiledKeyEntry struct {
	entry                      PolicyKeyEntry
	ipAccess                   *compiledIPAccess
	endpointAccess             *compiledEndpointAccess
	scheduleAccess             *compiledScheduleAccess
	requestQuota               *compiledRequestQuota
	softQuota                  *compiledKeySoftQuota
	modelAccess                *compiledModelAccess
	pools                      []compiledSharedPool
	modelLimits                map[string]ModelTrafficSpec
	hasAnyHardQuota            bool
	needsStaticModelExtraction bool
	needsStaticCanonicalModel  bool
}

type compiledPolicySnapshot struct {
	snapshot          PolicySnapshot
	installationID    string
	generation        string
	restoreEpoch      uint64
	stateVersion      uint64
	appliedAt         time.Time
	appliedWallMs     int64
	appliedMono       time.Time
	useMonoElapsed    bool
	maxObservedWallMs atomic.Int64
	scopeEpoch        uint64
	globalAccess      compiledGlobalAccess
	globalLimits      GlobalTrafficLimits
	poolsByID         map[string]compiledSharedPool
	byDigest          map[string]*compiledKeyEntry
}

func (c *compiledPolicySnapshot) effectiveExpiryNowMs(wallNow time.Time, monoNowFn func() time.Time) int64 {
	wallMs := wallNow.UnixMilli()
	if c == nil {
		return wallMs
	}
	observed := advanceAtomicMax(&c.maxObservedWallMs, wallMs)
	if c.useMonoElapsed && monoNowFn != nil {
		if monoElapsedMs := monoNowFn().Sub(c.appliedMono).Milliseconds(); monoElapsedMs > 0 {
			if monoNowMs := c.appliedWallMs + monoElapsedMs; monoNowMs > observed {
				observed = monoNowMs
			}
		}
	}
	return observed
}
type policyScope struct {
	installationID string
	generation     string
}

// PolicyStore holds the active immutable PolicySnapshot behind an atomic.Pointer
// for lock-free hot-path evaluation and supports background polling from Manager.
type PolicyStore struct {
	fetch                    func(context.Context) (PolicySnapshot, error)
	expectedInstallationID   func() string
	expectedGeneration       func() string
	pollInterval             time.Duration
	queryTimeout             time.Duration
	sweepInterval            time.Duration
	now                      func() time.Time
	customClock              bool
	monoNow                  func() time.Time
	autoRefreshOrigin        time.Time
	failClosedOnEmpty        bool
	failClosedOnUnknown      bool
	trustedProxies           []netip.Prefix
	defaultGlobalTraffic     GlobalTrafficLimits
	defaultGlobalIPAllowlist []netip.Prefix
	defaultGlobalIPDenylist  []netip.Prefix
	durableStateDir          string
	reservedModelPrefixes    []string
	limiter                  *trafficLimiter
	runtimeQuota             *runtimeQuotaTracker
	durableState             *durableQuotaState
	preReadBudget            *preReadMemoryBudget
	boundScope               atomic.Pointer[policyScope]
	current                  atomic.Pointer[compiledPolicySnapshot]
	applyMu                  sync.Mutex
	scopeEpoch               atomic.Uint64
	quotaTransitionMu        sync.RWMutex
	quotaStateVersion        uint64
	clockHighWaterMs         atomic.Int64
	rollbackErr              atomic.Pointer[string]
	beforeApplyPublish       func() // test hook between shard reconcile and s.current.Store
	hookMu                   sync.RWMutex
	onRevoke                 func([]string)
	onConnCheck              func(func(clientIP, protocol, reqPath string, specialUngoverned bool, digest string, requireKnown bool) bool)
	onHTTPReqCheck           func(func(clientIP, protocol, reqPath, requestedModel string, specialUngoverned bool, digest string, requireKnown bool) bool)
	onHTTPReqMetaCheck       func(func(clientIP, protocol, reqPath, requestedModel string, specialUngoverned, isCatalogList bool, boundACL *compiledModelAccess, digest string, requireKnown bool) bool)
	onSweep                  func()
	bgStarted                atomic.Bool
	refreshTriggerCh         chan struct{}
	lastAutoRefreshMono      atomic.Int64
	refreshFailures          atomic.Uint64
	lastRefreshErr           atomic.Pointer[string]
	rejectedQuota            atomic.Uint64
	rejectedModelACL         atomic.Uint64
	rejectedIPACL            atomic.Uint64
	rejectedEndpointACL      atomic.Uint64
	rejectedScheduleACL      atomic.Uint64
	rejectedTempIPBan        atomic.Uint64
	rejectedSoftQuota        atomic.Uint64
	rejectedSoftCoverage     atomic.Uint64
	rejectedSharedPoolQuota  atomic.Uint64
	testBeforeQuotaLock      func()
	testInsideQuotaRLock     func()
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

// WithDefaultGlobalIPAccess configures fallback global IP allowlist/denylist prefixes
// enforced alongside snapshot globalAccess.ipAccess.
func WithDefaultGlobalIPAccess(allowlist, denylist []netip.Prefix) PolicyStoreOption {
	normalize := func(src []netip.Prefix) []netip.Prefix {
		if len(src) == 0 {
			return nil
		}
		out := make([]netip.Prefix, 0, len(src))
		for _, p := range src {
			if !p.IsValid() {
				continue
			}
			if p.Addr().Is4In6() && p.Bits() >= 96 {
				p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
			}
			out = append(out, p.Masked())
		}
		return out
	}
	return func(s *PolicyStore) {
		s.defaultGlobalIPAllowlist = normalize(allowlist)
		s.defaultGlobalIPDenylist = normalize(denylist)
	}
}

// WithDurableStateDir configures the dedicated Ingress execution-state
// directory used to persist crash_durable request quotas and FC-02 anti-rollback
// metadata (quota-state.json). Empty dir disables durable persistence; any key
// carrying crash_durable rules fails closed with 503 durable_quota_state_unavailable.
func WithDurableStateDir(dir string) PolicyStoreOption {
	return func(s *PolicyStore) {
		s.durableStateDir = strings.TrimSpace(dir)
	}
}

// WithReservedModelPrefixes appends additional reserved internal model prefixes
// beyond the built-in DefaultReservedModelPrefixes ("cpamp/").
func WithReservedModelPrefixes(prefixes []string) PolicyStoreOption {
	return func(s *PolicyStore) {
		s.reservedModelPrefixes = normalizeReservedModelPrefixes(prefixes)
	}
}

// WithPreReadMemoryBudget overrides the global and per-key in-flight heap
// budget enforced during Step 4 JSON body pre-reads for model extraction.
func WithPreReadMemoryBudget(globalMax, perKeyMax int64) PolicyStoreOption {
	return func(s *PolicyStore) {
		if globalMax > 0 {
			s.preReadBudget = newPreReadMemoryBudget(globalMax, perKeyMax)
		}
	}
}

// WithPolicyClock overrides the clock used by PolicyStore for snapshot validity,
// quota window evaluation, and durable state loading.
func WithPolicyClock(now func() time.Time) PolicyStoreOption {
	return func(s *PolicyStore) {
		if now != nil {
			s.now = now
			s.customClock = true
		}
	}
}

// WithPolicyMonotonicClock overrides the monotonic clock used by PolicyStore
// for snapshot TTL and key expiry monotonicity when the wall clock steps backward.
func WithPolicyMonotonicClock(fn func() time.Time) PolicyStoreOption {
	return func(s *PolicyStore) {
		if fn != nil {
			s.monoNow = fn
		}
	}
}

// NewPolicyStore creates a PolicyStore backed by the given fetch function.
func NewPolicyStore(fetch func(context.Context) (PolicySnapshot, error), opts ...PolicyStoreOption) *PolicyStore {
	s := &PolicyStore{
		fetch:                 fetch,
		pollInterval:          DefaultPolicySnapshotPollInterval,
		queryTimeout:          DefaultPolicySnapshotQueryTimeout,
		sweepInterval:         DefaultPolicyExpirySweepInterval,
		now:                   time.Now,
		limiter:               newTrafficLimiter(),
		runtimeQuota:          newRuntimeQuotaTracker(),
		preReadBudget:         newPreReadMemoryBudget(defaultMaxGlobalPreReadBytes, defaultMaxPerKeyPreReadBytes),
		reservedModelPrefixes: normalizeReservedModelPrefixes(nil),
		refreshTriggerCh:      make(chan struct{}, 1),
	}
	s.scopeEpoch.Store(1)
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	s.autoRefreshOrigin = s.monoClock()
	if s.durableStateDir != "" {
		var loadNowMs int64
		if s.customClock {
			loadNowMs = s.now().UnixMilli()
		}
		s.durableState = openDurableQuotaState(s.durableStateDir, loadNowMs)
		s.clockHighWaterMs.Store(s.durableState.clockHighWater())
		if msg := s.durableState.rollbackErrorString(); msg != "" {
			s.rollbackErr.Store(&msg)
		}
	}
	return s
}

// Close releases OS resources owned by the PolicyStore, including the
// exclusive single-writer lock on the durable quota state directory.
func (s *PolicyStore) Close() error {
	if s == nil || s.durableState == nil {
		return nil
	}
	return s.durableState.Close()
}

func (s *PolicyStore) latchRollbackFault(err error, nowMs int64) {
	if s == nil || err == nil {
		return
	}
	msg := err.Error()
	s.rollbackErr.Store(&msg)
	if s.durableState != nil {
		s.durableState.latchRollbackError(err, nowMs)
	}
}

func (s *PolicyStore) setRollbackFaultMem(err error) {
	if s == nil || err == nil {
		return
	}
	msg := err.Error()
	s.rollbackErr.Store(&msg)
}

func (s *PolicyStore) clearRollbackFault() {
	if s == nil {
		return
	}
	s.rollbackErr.Store(nil)
}

func (s *PolicyStore) monoClock() time.Time {
	if s != nil && s.monoNow != nil {
		return s.monoNow()
	}
	return time.Now()
}

func (s *PolicyStore) hasRollbackFault() bool {
	if s == nil {
		return false
	}
	p := s.rollbackErr.Load()
	return p != nil && *p != ""
}

// TriggerRefresh wakes the background PolicyStore poll loop immediately.
// Concurrent triggers are coalesced without blocking.
func (s *PolicyStore) TriggerRefresh() {
	if s == nil || s.refreshTriggerCh == nil {
		return
	}
	select {
	case s.refreshTriggerCh <- struct{}{}:
	default:
	}
}

func (s *PolicyStore) triggerAutoRefresh() {
	if s == nil {
		return
	}
	nowNs := s.monoClock().Sub(s.autoRefreshOrigin).Nanoseconds() + 1
	if nowNs <= 0 {
		nowNs = 1
	}
	for {
		prev := s.lastAutoRefreshMono.Load()
		if prev > 0 && nowNs >= prev && nowNs-prev < int64(autoRefreshCooldown) {
			return
		}
		if s.lastAutoRefreshMono.CompareAndSwap(prev, nowNs) {
			break
		}
	}
	s.TriggerRefresh()
}

func (s *PolicyStore) revokeIneligibleConnectionsAndRequests() {
	if s == nil {
		return
	}
	s.hookMu.RLock()
	connCheckHook := s.onConnCheck
	httpReqCheckHook := s.onHTTPReqCheck
	httpReqMetaCheckHook := s.onHTTPReqMetaCheck
	s.hookMu.RUnlock()
	if connCheckHook != nil {
		connCheckHook(s.IsTrackedWSConnActive)
	}
	if httpReqCheckHook != nil {
		httpReqCheckHook(s.IsTrackedHTTPRequestActive)
	}
	if httpReqMetaCheckHook != nil {
		httpReqMetaCheckHook(s.isTrackedHTTPRequestActiveWithMeta)
	}
}

func (s *PolicyStore) revokeAllConnectionsAndRequests() {
	if s == nil {
		return
	}
	s.hookMu.RLock()
	connCheckHook := s.onConnCheck
	httpReqCheckHook := s.onHTTPReqCheck
	httpReqMetaCheckHook := s.onHTTPReqMetaCheck
	s.hookMu.RUnlock()
	if connCheckHook != nil {
		connCheckHook(func(string, string, string, bool, string, bool) bool { return false })
	}
	if httpReqCheckHook != nil {
		httpReqCheckHook(func(string, string, string, string, bool, string, bool) bool { return false })
	}
	if httpReqMetaCheckHook != nil {
		httpReqMetaCheckHook(func(string, string, string, string, bool, bool, *compiledModelAccess, string, bool) bool { return false })
	}
}

// NewManagerPolicyFetcher builds a fetcher that reads GET /internal/governance/policy-snapshot
// from the given Manager base URL.
func NewManagerPolicyFetcher(managerURL *url.URL, client *http.Client) func(context.Context) (PolicySnapshot, error) {
	return NewManagerPolicyFetcherWithToken(managerURL, client, "")
}

// NewManagerPolicyFetcherWithToken builds a fetcher that reads
// GET /internal/governance/policy-snapshot from the given Manager base URL and
// attaches Authorization: Bearer <token> when internalToken is non-empty.
func NewManagerPolicyFetcherWithToken(managerURL *url.URL, client *http.Client, internalToken string) func(context.Context) (PolicySnapshot, error) {
	if client == nil {
		var transport http.RoundTripper
		if base, ok := http.DefaultTransport.(*http.Transport); ok {
			cloned := base.Clone()
			cloned.Proxy = nil
			transport = cloned
		}
		client = &http.Client{
			Transport: transport,
			Timeout:   DefaultPolicySnapshotQueryTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	} else {
		clonedClient := *client
		clonedClient.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
		client = &clonedClient
	}
	endpoint := *managerURL
	endpoint.Path = strings.TrimRight(endpoint.Path, "/") + PolicySnapshotPath
	endpoint.RawPath = ""
	endpoint.RawQuery = ""
	endpoint.Fragment = ""
	target := endpoint.String()
	token := strings.TrimSpace(internalToken)

	return func(ctx context.Context) (PolicySnapshot, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return PolicySnapshot{}, err
		}
		req.Header.Set("Accept", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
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

// SetConnRevocationHook registers a callback invoked whenever Apply needs to close
// individual WebSocket connections (including keyless or IP/endpoint-restricted connections).
func (s *PolicyStore) SetConnRevocationHook(fn func(isActive func(clientIP, protocol, reqPath string, specialUngoverned bool, digest string, requireKnown bool) bool)) {
	if s == nil {
		return
	}
	s.hookMu.Lock()
	s.onConnCheck = fn
	s.hookMu.Unlock()
}

// SetHTTPRequestRevocationHook registers a callback invoked whenever PolicyStore
// needs to cancel in-flight HTTP/SSE requests whose eligibility has been revoked.
func (s *PolicyStore) SetHTTPRequestRevocationHook(fn func(isActive func(clientIP, protocol, reqPath, requestedModel string, specialUngoverned bool, digest string, requireKnown bool) bool)) {
	if s == nil {
		return
	}
	s.hookMu.Lock()
	s.onHTTPReqCheck = fn
	s.hookMu.Unlock()
}

func (s *PolicyStore) setHTTPRequestMetaRevocationHook(
	fn func(isActive func(clientIP, protocol, reqPath, requestedModel string, specialUngoverned, isCatalogList bool, boundACL *compiledModelAccess, digest string, requireKnown bool) bool),
) {
	if s == nil {
		return
	}
	s.hookMu.Lock()
	s.onHTTPReqMetaCheck = fn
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
	if s.scopeEpoch.Load() == 0 {
		s.scopeEpoch.Store(1)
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
	var newEpoch uint64
	var now time.Time
	if changed {
		newEpoch = s.scopeEpoch.Add(1)
		s.quotaTransitionMu.Lock()
		s.quotaStateVersion++
		s.current.Store(nil)
		s.runtimeQuota.resetAll()
		s.clockHighWaterMs.Store(0)
		s.quotaTransitionMu.Unlock()
		now = s.now()
		s.limiter.reconcileGlobalTraffic(GlobalTrafficLimits{}, newEpoch, 0, now)
		s.limiter.reconcileGlobalIPs(newEpoch, GlobalTrafficLimits{}, 0, now)
		s.limiter.reconcileKeys(nil, newEpoch, 0, now)
		s.limiter.reconcileModels(nil, newEpoch, 0, now)
		s.limiter.reconcileInvalidKeys(newEpoch, 0, 0, 0, now)
		s.limiter.reconcileAnomalyIPBan(nil, newEpoch, 0, now)
	}
	s.applyMu.Unlock()
	if changed {
		s.limiter.wakeAllQueued()
		s.revokeAllConnectionsAndRequests()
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
	Enabled                      bool   `json:"enabled"`
	HasSnapshot                  bool   `json:"hasSnapshot"`
	AppliedRevision              int64  `json:"appliedRevision"`
	RestoreEpoch                 uint64 `json:"restoreEpoch"`
	InstallationID               string `json:"installationId"`
	Generation                   string `json:"generation"`
	ExpiresAtMs                  int64  `json:"expiresAtMs"`
	SnapshotExpired              bool   `json:"snapshotExpired"`
	ScopeMismatch                bool   `json:"scopeMismatch"`
	RefreshFailures              uint64 `json:"refreshFailures"`
	LastRefreshError             string `json:"lastRefreshError"`
	ActiveInFlight               int64  `json:"activeInFlight"`
	RejectedRateLimit            uint64 `json:"rejectedRateLimit"`
	RejectedConcurrency          uint64 `json:"rejectedConcurrency"`
	RejectedBodyTooLarge         uint64 `json:"rejectedBodyTooLarge"`
	RejectedInvalidKeyRate       uint64 `json:"rejectedInvalidKeyRate"`
	RejectedCapacity             uint64 `json:"rejectedCapacity"`
	RejectedWSConnections        uint64 `json:"rejectedWsConnections"`
	RejectedQuota                uint64 `json:"rejectedQuota"`
	RejectedModelACL             uint64 `json:"rejectedModelACL"`
	RejectedIPACL                uint64 `json:"rejectedIpAcl"`
	RejectedEndpointACL          uint64 `json:"rejectedEndpointAcl"`
	RejectedScheduleACL          uint64 `json:"rejectedScheduleAcl"`
	RejectedTempIPBan            uint64 `json:"rejectedTempIpBan"`
	RejectedSoftQuota            uint64 `json:"rejectedSoftQuota"`
	RejectedSoftCoverage         uint64 `json:"rejectedSoftCoverage"`
	RejectedSharedPoolQuota      uint64 `json:"rejectedSharedPoolQuota"`
	QueuedNow                    int64  `json:"queuedNow"`
	QueueRejectedFull            uint64 `json:"queueRejectedFull"`
	QueueTimedOut                uint64 `json:"queueTimedOut"`
	QueueCanceled                uint64 `json:"queueCanceled"`
	TrackedKeys                  int64  `json:"trackedKeys"`
	TrackedInvalidIPs            int64  `json:"trackedInvalidIPs"`
	TrackedClientIPs             int64  `json:"trackedClientIps"`
	TrackedBannedIPs             int64  `json:"trackedBannedIps"`
	ActiveWSConnections          int64  `json:"activeWsConnections"`
	UsageWatermarkState          string `json:"usageWatermarkState,omitempty"`
	DurableStateConfigured       bool   `json:"durableStateConfigured"`
	DurableStateHealthy          bool   `json:"durableStateHealthy"`
	DurableStateError            string `json:"durableStateError"`
	DurableInitFailed            bool   `json:"durableInitFailed"`
	DurableMetaFailed            bool   `json:"durableMetaFailed"`
	DurablePendingEpochReset     bool   `json:"durablePendingEpochReset"`
	DurablePendingRevisionSync   bool   `json:"durablePendingRevisionSync"`
	DurableRollbackLatched       bool   `json:"durableRollbackLatched"`
	DurableRollbackLatchedEpoch  uint64 `json:"durableRollbackLatchedEpoch,omitempty"`
	DurableLedgerCorrupt         bool   `json:"durableLedgerCorrupt"`
	DurablePersistUncertain      bool   `json:"durablePersistUncertain"`
	DurableLastError             string `json:"durableLastError"`
	DurableStateBytes            int64  `json:"durableStateBytes"`
	DurableStateMaxBytes         int64  `json:"durableStateMaxBytes"`
	DurableEntryCount            int    `json:"durableEntryCount"`
	DurableCapacityExceededCount uint64 `json:"durableCapacityExceededCount"`
}

// Diagnostics returns a lock-free snapshot of the policy store's current status.
func (s *PolicyStore) Diagnostics() PolicyDiagnostics {
	if s == nil {
		return PolicyDiagnostics{Enabled: false}
	}
	dd := s.durableState.diagnostics()
	if p := s.rollbackErr.Load(); p != nil && *p != "" {
		dd.healthy = false
		dd.rollbackLatched = true
		if dd.rollbackLatchedEpoch == 0 {
			if compiled := s.current.Load(); compiled != nil {
				dd.rollbackLatchedEpoch = compiled.restoreEpoch
			} else if dd.restoreEpoch > 0 {
				dd.rollbackLatchedEpoch = dd.restoreEpoch
			}
		}
		if dd.errStr == "" {
			dd.errStr = *p
		}
		if dd.lastError == "" {
			dd.lastError = *p
		}
	}
	diag := PolicyDiagnostics{
		Enabled:                      true,
		RestoreEpoch:                 dd.restoreEpoch,
		RefreshFailures:              s.RefreshFailures(),
		LastRefreshError:             s.LastRefreshError(),
		RejectedQuota:                s.rejectedQuota.Load(),
		RejectedModelACL:             s.rejectedModelACL.Load(),
		RejectedIPACL:                s.rejectedIPACL.Load(),
		RejectedEndpointACL:          s.rejectedEndpointACL.Load(),
		RejectedScheduleACL:          s.rejectedScheduleACL.Load(),
		RejectedTempIPBan:            s.rejectedTempIPBan.Load(),
		RejectedSoftQuota:            s.rejectedSoftQuota.Load(),
		RejectedSoftCoverage:         s.rejectedSoftCoverage.Load(),
		RejectedSharedPoolQuota:      s.rejectedSharedPoolQuota.Load(),
		DurableStateConfigured:       dd.configured,
		DurableStateHealthy:          dd.healthy,
		DurableStateError:            dd.errStr,
		DurableInitFailed:            dd.initFailed,
		DurableMetaFailed:            dd.metaFailed,
		DurablePendingEpochReset:     dd.pendingEpochReset,
		DurablePendingRevisionSync:   dd.pendingRevisionSync,
		DurableRollbackLatched:       dd.rollbackLatched,
		DurableRollbackLatchedEpoch:  dd.rollbackLatchedEpoch,
		DurableLedgerCorrupt:         dd.ledgerCorrupt,
		DurablePersistUncertain:      dd.persistUncertain,
		DurableLastError:             dd.lastError,
		DurableStateBytes:            dd.stateBytes,
		DurableStateMaxBytes:         dd.stateMaxBytes,
		DurableEntryCount:            dd.entryCount,
		DurableCapacityExceededCount: dd.capacityExceededCount,
	}
	if s.limiter != nil {
		diag.ActiveInFlight = s.limiter.activeInFlight.Load()
		diag.RejectedRateLimit = s.limiter.rejectedRateLimit.Load()
		diag.RejectedConcurrency = s.limiter.rejectedConcurrency.Load()
		diag.RejectedBodyTooLarge = s.limiter.rejectedBodyTooLarge.Load()
		diag.RejectedInvalidKeyRate = s.limiter.rejectedInvalidKeyRate.Load()
		diag.RejectedCapacity = s.limiter.rejectedCapacity.Load()
		diag.RejectedWSConnections = s.limiter.rejectedWSConnections.Load()
		diag.TrackedKeys = s.limiter.trackedKeys.Load()
		diag.TrackedInvalidIPs = s.limiter.trackedInvalidIPs.Load()
		diag.TrackedClientIPs = s.limiter.trackedClientIPs.Load()
		diag.ActiveWSConnections = s.limiter.activeWSConnections.Load()
		if s.limiter.queue != nil {
			diag.QueuedNow = s.limiter.queue.queuedNow.Load()
			diag.QueueRejectedFull = s.limiter.queue.rejectedFull.Load()
			diag.QueueTimedOut = s.limiter.queue.timedOut.Load()
			diag.QueueCanceled = s.limiter.queue.canceled.Load()
		}
		if s.limiter.ipBan != nil {
			diag.TrackedBannedIPs = s.limiter.ipBan.trackedCount()
		}
	}
	if compiled := s.current.Load(); compiled != nil {
		expiryNowMs := compiled.effectiveExpiryNowMs(s.now(), s.monoClock)
		diag.HasSnapshot = true
		diag.AppliedRevision = compiled.snapshot.Revision
		diag.RestoreEpoch = compiled.snapshot.RestoreEpoch
		diag.InstallationID = compiled.snapshot.InstallationID
		diag.Generation = compiled.snapshot.Generation
		diag.ExpiresAtMs = compiled.snapshot.ExpiresAtMs
		diag.SnapshotExpired = expiryNowMs >= compiled.snapshot.ExpiresAtMs
		if compiled.snapshot.UsageWatermark != nil {
			diag.UsageWatermarkState = compiled.snapshot.UsageWatermark.State
		}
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
	if snap.UsageWatermark != nil {
		wm := *snap.UsageWatermark
		snap.UsageWatermark = &wm
	}
	snap.GlobalAccess = cloneGlobalAccessLimits(snap.GlobalAccess)
	if snap.GlobalTraffic != nil {
		gt := *snap.GlobalTraffic
		snap.GlobalTraffic = &gt
	}
	snap.DurableRetain = clonePolicySnapshotDurableRetain(snap.DurableRetain)
	if snap.Pools != nil {
		pools := make([]PolicySnapshotSharedPool, len(snap.Pools))
		for i, p := range snap.Pools {
			cp := p
			cp.RequestQuota = slices.Clone(p.RequestQuota)
			cp.SoftQuota = cloneSoftQuotaHoldSpecs(p.SoftQuota)
			pools[i] = cp
		}
		snap.Pools = pools
	}
	snap.Keys = slices.Clone(snap.Keys)
	for i := range snap.Keys {
		snap.Keys[i].PoolIDs = slices.Clone(snap.Keys[i].PoolIDs)
		snap.Keys[i].IPAccess = cloneKeyIPAccessSpec(snap.Keys[i].IPAccess)
		snap.Keys[i].EndpointAccess = cloneKeyEndpointAccessSpec(snap.Keys[i].EndpointAccess)
		snap.Keys[i].ScheduleAccess = cloneKeyScheduleAccessSpec(snap.Keys[i].ScheduleAccess)
		if snap.Keys[i].Traffic != nil {
			t := *snap.Keys[i].Traffic
			if snap.Keys[i].Traffic.ModelLimits != nil {
				t.ModelLimits = slices.Clone(snap.Keys[i].Traffic.ModelLimits)
			}
			snap.Keys[i].Traffic = &t
		}
		snap.Keys[i].RequestQuota = cloneKeyRequestQuota(snap.Keys[i].RequestQuota)
		snap.Keys[i].SoftQuota = cloneKeySoftQuotaSpec(snap.Keys[i].SoftQuota)
		snap.Keys[i].ModelAccess = cloneKeyModelAccess(snap.Keys[i].ModelAccess)
	}
	return snap, true
}

// Apply validates and atomically installs a new PolicySnapshot.
// It rejects unknown schema versions, empty/mismatched installation IDs,
// non-positive or regressive revisions, and malformed key entries.
//
// Linearization boundary: under s.applyMu, traffic reconcilers advance each
// state owner's appliedRevision to Rev N BEFORE s.current.Store publishes Rev N.
// Any request acquiring a mutex before that owner's reconcile runs strictly
// under < N and is settled by Apply(N); any request arriving after with
// snapshot revision < N performs zero mutation, returns staleRevision, fences
// on s.applyMu, and re-evaluates against >= N.
func (s *PolicyStore) Apply(snap PolicySnapshot) error {
	if s == nil {
		return errors.New("policy store is nil")
	}
	switch snap.SchemaVersion {
	case LegacyPolicySnapshotSchemaVersion, PolicySnapshotSchemaVersionV2, PolicySnapshotSchemaVersionV3, PolicySnapshotSchemaVersion:
	default:
		return fmt.Errorf("unsupported policy snapshot schemaVersion %d", snap.SchemaVersion)
	}
	if snap.RestoreEpoch == 0 {
		snap.RestoreEpoch = 1
	}
	snap.InstallationID = strings.TrimSpace(snap.InstallationID)
	snap.Generation = strings.TrimSpace(snap.Generation)
	if snap.InstallationID == "" {
		return errors.New("policy snapshot missing installationId")
	}
	if snap.Revision <= 0 {
		return fmt.Errorf("invalid policy snapshot revision %d", snap.Revision)
	}
	if snap.PublicationVersion < 0 {
		return fmt.Errorf("invalid policy snapshot publicationVersion %d", snap.PublicationVersion)
	}
	normRetain, retainIdx, err := validateAndCompileDurableRetain(snap.DurableRetain)
	if err != nil {
		return err
	}
	snap.DurableRetain = normRetain
	if snap.UsageWatermark != nil {
		wm := *snap.UsageWatermark
		wm.State = strings.ToLower(strings.TrimSpace(wm.State))
		switch wm.State {
		case "current", "warming", "lagging", "disconnected", "gap", "unknown":
		default:
			return fmt.Errorf("policy snapshot invalid usageWatermark.state %q", snap.UsageWatermark.State)
		}
		if wm.EvaluatedAtMs < 0 || wm.LastProcessedEventID < 0 || wm.MaxEventID < 0 || wm.MaxFreshnessLagMs < 0 {
			return errors.New("policy snapshot usageWatermark contains negative counters or timestamps")
		}
		if !isValidHoldReason(wm.Reason) {
			return errors.New("policy snapshot usageWatermark.reason contains invalid characters")
		}
		snap.UsageWatermark = &wm
	}
	globalAccessSpec, compiledGlobalAcc, err := validateAndCompileGlobalAccess(snap.GlobalAccess)
	if err != nil {
		return err
	}
	snap.GlobalAccess = globalAccessSpec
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
	keepQuotaKeys := make(map[quotaCounterKey]uint64)
	keepDurableKeys := make(map[quotaCounterKey]uint64)
	var poolsCopy []PolicySnapshotSharedPool
	poolsByID := make(map[string]compiledSharedPool, len(snap.Pools))
	if len(snap.Pools) > 0 {
		poolsCopy = make([]PolicySnapshotSharedPool, len(snap.Pools))
		for i, pool := range snap.Pools {
			if !isValidRuleID(pool.PoolID) {
				return fmt.Errorf("policy snapshot pool at index %d has invalid poolId %q", i, pool.PoolID)
			}
			if _, dup := poolsByID[pool.PoolID]; dup {
				return fmt.Errorf("policy snapshot contains duplicate poolId %q", pool.PoolID)
			}
			if pool.PoolRevision < 0 {
				return fmt.Errorf("policy snapshot pool %q has negative poolRevision %d", pool.PoolID, pool.PoolRevision)
			}
			normRQ, compiledRQ, hasDur, hasModHard, err := validateAndCompileQuotaRuleList(
				fmt.Sprintf("policy snapshot pool %q requestQuota", pool.PoolID),
				pool.RequestQuota,
				true,
			)
			if err != nil {
				return err
			}
			normSQ, compiledSQ, hasModSoft, err := validateAndCompileSoftQuotaHoldList(
				fmt.Sprintf("policy snapshot pool %q", pool.PoolID),
				pool.SoftQuota,
			)
			if err != nil {
				return err
			}
			poolsCopy[i] = PolicySnapshotSharedPool{
				PoolID:       pool.PoolID,
				PoolRevision: pool.PoolRevision,
				RequestQuota: normRQ,
				SoftQuota:    normSQ,
			}
			poolsByID[pool.PoolID] = compiledSharedPool{
				poolID:            pool.PoolID,
				poolRevision:      pool.PoolRevision,
				requestQuota:      compiledRQ,
				softQuota:         compiledSQ,
				hasDurableQuota:   hasDur,
				hasModelHardQuota: hasModHard,
				hasModelSoftQuota: hasModSoft,
			}
			for _, cr := range compiledRQ {
				ck := quotaCounterKey{
					scopeType: QuotaScopeTypePool,
					scopeID:   pool.PoolID,
					policyID:  pool.PoolID,
					ruleID:    cr.rule.RuleID,
				}
				if cr.rule.Durability == QuotaDurabilityRuntimeLocal {
					keepQuotaKeys[ck] = cr.windowHash
				} else if cr.rule.Durability == QuotaDurabilityCrashDurable {
					keepDurableKeys[ck] = cr.windowHash
				}
			}
		}
	}
	snap.Pools = poolsCopy

	// Stateless key entry validation before acquiring applyMu.
	keysCopy := make([]PolicyKeyEntry, len(snap.Keys))
	byDigest := make(map[string]*compiledKeyEntry, len(snap.Keys))
	keyConfigs := make(map[string]keyRPMConfig, len(snap.Keys))
	keyModelConfigs := make(map[string][]ModelTrafficSpec)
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
		if len(entry.PoolIDs) > MaxPoolsPerKey {
			return fmt.Errorf("policy snapshot key %q poolIds count %d exceeds maximum %d", entry.KeyID, len(entry.PoolIDs), MaxPoolsPerKey)
		}
		var compiledPools []compiledSharedPool
		var normPoolIDs []string
		hasPoolHard := false
		hasPoolModelHard := false
		if len(entry.PoolIDs) > 0 {
			normPoolIDs = make([]string, len(entry.PoolIDs))
			compiledPools = make([]compiledSharedPool, 0, len(entry.PoolIDs))
			seenPools := make(map[string]struct{}, len(entry.PoolIDs))
			for j, pid := range entry.PoolIDs {
				if !isValidRuleID(pid) {
					return fmt.Errorf("policy snapshot key %q poolIds[%d] %q is invalid", entry.KeyID, j, pid)
				}
				if _, dup := seenPools[pid]; dup {
					return fmt.Errorf("policy snapshot key %q contains duplicate poolId %q", entry.KeyID, pid)
				}
				cp, exists := poolsByID[pid]
				if !exists {
					return fmt.Errorf("policy snapshot key %q references unknown poolId %q", entry.KeyID, pid)
				}
				seenPools[pid] = struct{}{}
				normPoolIDs[j] = pid
				compiledPools = append(compiledPools, cp)
				if len(cp.requestQuota) > 0 {
					hasPoolHard = true
				}
				if cp.hasModelHardQuota {
					hasPoolModelHard = true
				}
			}
		}
		entry.PoolIDs = normPoolIDs

		ipSpec, compiledIPACL, err := validateAndCompileKeyIPAccess(entry.KeyID, entry.IPAccess)
		if err != nil {
			return err
		}
		entry.IPAccess = ipSpec
		epSpec, compiledEPACL, err := validateAndCompileKeyEndpointAccess(entry.KeyID, entry.EndpointAccess)
		if err != nil {
			return err
		}
		entry.EndpointAccess = epSpec
		schedSpec, compiledSchedACL, err := validateAndCompileKeyScheduleAccess(entry.KeyID, entry.ScheduleAccess)
		if err != nil {
			return err
		}
		entry.ScheduleAccess = schedSpec

		var modelLimitsMap map[string]ModelTrafficSpec
		if entry.Traffic != nil {
			t := *entry.Traffic
			t.PolicyID = strings.TrimSpace(t.PolicyID)
			t.RPMRuleID = strings.TrimSpace(t.RPMRuleID)
			t.RPSRuleID = strings.TrimSpace(t.RPSRuleID)
			t.ConcurrencyRuleID = strings.TrimSpace(t.ConcurrencyRuleID)
			t.WSConnectionsRuleID = strings.TrimSpace(t.WSConnectionsRuleID)
			t.BodySizeRuleID = strings.TrimSpace(t.BodySizeRuleID)
			if t.ModelLimits != nil {
				t.ModelLimits = slices.Clone(t.ModelLimits)
			}
			if err := validateKeyTrafficLimits(entry.KeyID, &t); err != nil {
				return err
			}
			if t.IsZero() {
				entry.Traffic = nil
			} else {
				entry.Traffic = &t
				if len(t.ModelLimits) > 0 {
					modelLimitsMap = make(map[string]ModelTrafficSpec, len(t.ModelLimits))
					for _, ml := range t.ModelLimits {
						modelLimitsMap[ml.Model] = ml
					}
				}
			}
		}
		reqQuotaSpec, compiledQuota, err := validateAndCompileKeyRequestQuota(entry.KeyID, entry.RequestQuota)
		if err != nil {
			return err
		}
		entry.RequestQuota = reqQuotaSpec
		softQuotaSpec, compiledSoftQuota, err := validateAndCompileKeySoftQuota(entry.KeyID, entry.SoftQuota)
		if err != nil {
			return err
		}
		entry.SoftQuota = softQuotaSpec
		modelAccessSpec, compiledACL, err := validateAndCompileKeyModelAccess(entry.KeyID, entry.ModelAccess)
		if err != nil {
			return err
		}
		entry.ModelAccess = modelAccessSpec

		if _, dup := byDigest[entry.KeyDigest]; dup {
			return fmt.Errorf("policy snapshot contains duplicate keyDigest for key %q", entry.KeyID)
		}
		var rpmCfg keyRPMConfig
		if entry.Traffic != nil {
			rpmCfg = keyRPMConfig{
				rpm:      entry.Traffic.RPM,
				burst:    entry.Traffic.Burst,
				rps:      entry.Traffic.RPS,
				rpsBurst: entry.Traffic.RPSBurst,
			}
		}
		if entry.Lifecycle == KeyLifecycleActive {
			activeKeyIDs[entry.KeyID] = true
			keyConfigs[entry.KeyID] = rpmCfg
			if entry.Traffic != nil && len(entry.Traffic.ModelLimits) > 0 {
				keyModelConfigs[entry.KeyID] = entry.Traffic.ModelLimits
			} else {
				delete(keyModelConfigs, entry.KeyID)
			}
		} else if !activeKeyIDs[entry.KeyID] {
			if prevCfg, exists := keyConfigs[entry.KeyID]; !exists || (prevCfg.rpm <= 0 && prevCfg.rps <= 0 && (rpmCfg.rpm > 0 || rpmCfg.rps > 0)) {
				keyConfigs[entry.KeyID] = rpmCfg
			}
			if entry.Traffic != nil && len(entry.Traffic.ModelLimits) > 0 && len(keyModelConfigs[entry.KeyID]) == 0 {
				keyModelConfigs[entry.KeyID] = entry.Traffic.ModelLimits
			}
		}
		if compiledQuota != nil && entry.Lifecycle != KeyLifecycleRevoked {
			for _, cr := range compiledQuota.rules {
				ck := quotaCounterKey{
					scopeType: QuotaScopeTypeKey,
					scopeID:   entry.KeyID,
					policyID:  compiledQuota.policyID,
					ruleID:    cr.rule.RuleID,
				}
				if cr.rule.Durability == QuotaDurabilityRuntimeLocal {
					keepQuotaKeys[ck] = cr.windowHash
				} else if cr.rule.Durability == QuotaDurabilityCrashDurable {
					keepDurableKeys[ck] = cr.windowHash
				}
			}
		}
		hasAnyHardQuota := compiledQuota != nil || hasPoolHard
		needsStaticCanonicalModel := (compiledQuota != nil && compiledQuota.hasModelScoped) ||
			len(modelLimitsMap) > 0 ||
			hasPoolModelHard
		needsStaticModelExtraction := compiledACL != nil || needsStaticCanonicalModel
		keysCopy[i] = entry
		byDigest[entry.KeyDigest] = &compiledKeyEntry{
			entry:                      entry,
			ipAccess:                   compiledIPACL,
			endpointAccess:             compiledEPACL,
			scheduleAccess:             compiledSchedACL,
			requestQuota:               compiledQuota,
			softQuota:                  compiledSoftQuota,
			modelAccess:                compiledACL,
			pools:                      compiledPools,
			modelLimits:                modelLimitsMap,
			hasAnyHardQuota:            hasAnyHardQuota,
			needsStaticModelExtraction: needsStaticModelExtraction,
			needsStaticCanonicalModel:  needsStaticCanonicalModel,
		}
	}
	snap.Keys = keysCopy
	modelConfigs := make(map[modelTrafficKey]modelTrafficConfig)
	for keyID, specs := range keyModelConfigs {
		for _, ml := range specs {
			modelConfigs[modelTrafficKey{keyID: keyID, model: ml.Model}] = modelTrafficConfig{
				rpm:      ml.RPM,
				burst:    ml.Burst,
				rps:      ml.RPS,
				rpsBurst: ml.RPSBurst,
			}
		}
	}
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
	globalLimits := mergeGlobalTrafficLimits(s.defaultGlobalTraffic, snap.GlobalTraffic)
	prev := s.current.Load()
	var (
		epochIncreased bool
		runtimeReset   bool
		clockReset     bool
	)
	if prev != nil {
		if snap.InstallationID != prev.snapshot.InstallationID {
			s.applyMu.Unlock()
			return fmt.Errorf("policy snapshot installationId %q does not match current %q", snap.InstallationID, prev.snapshot.InstallationID)
		}
		if snap.Generation != prev.snapshot.Generation {
			s.applyMu.Unlock()
			return fmt.Errorf("policy snapshot generation %q does not match current %q", snap.Generation, prev.snapshot.Generation)
		}
		if snap.RestoreEpoch < prev.snapshot.RestoreEpoch {
			err := fmt.Errorf("policy snapshot restoreEpoch %d is older than current %d", snap.RestoreEpoch, prev.snapshot.RestoreEpoch)
			msg := err.Error()
			s.lastRefreshErr.Store(&msg)
			s.latchRollbackFault(err, nowMs)
			s.applyMu.Unlock()
			s.limiter.wakeAllQueued()
			s.revokeIneligibleConnectionsAndRequests()
			return err
		}
		if snap.RestoreEpoch == prev.snapshot.RestoreEpoch {
			if snap.Revision < prev.snapshot.Revision {
				err := fmt.Errorf("policy snapshot revision %d is older than current %d", snap.Revision, prev.snapshot.Revision)
				msg := err.Error()
				s.lastRefreshErr.Store(&msg)
				s.latchRollbackFault(err, nowMs)
				s.applyMu.Unlock()
				s.limiter.wakeAllQueued()
				s.revokeIneligibleConnectionsAndRequests()
				return err
			}
			if snap.Revision == prev.snapshot.Revision {
				if prev.snapshot.PublicationVersion > 0 {
					if snap.PublicationVersion == 0 {
						err := fmt.Errorf(
							"policy snapshot publicationVersion 0 cannot downgrade versioned state %d for revision %d",
							prev.snapshot.PublicationVersion, snap.Revision,
						)
						msg := err.Error()
						s.lastRefreshErr.Store(&msg)
						s.applyMu.Unlock()
						return err
					}
					if snap.PublicationVersion < prev.snapshot.PublicationVersion {
						err := fmt.Errorf(
							"policy snapshot publicationVersion %d is older than current %d for revision %d",
							snap.PublicationVersion, prev.snapshot.PublicationVersion, snap.Revision,
						)
						msg := err.Error()
						s.lastRefreshErr.Store(&msg)
						s.applyMu.Unlock()
						return err
					}
					if snap.PublicationVersion == prev.snapshot.PublicationVersion {
						if hasAuthoritativePolicyPayloadChanged(prev, snap, globalLimits, poolsByID, byDigest) {
							err := fmt.Errorf(
								"policy snapshot publicationVersion %d has conflicting payload for revision %d",
								snap.PublicationVersion, snap.Revision,
							)
							msg := err.Error()
							s.lastRefreshErr.Store(&msg)
							s.applyMu.Unlock()
							return err
						}
						if snap.GeneratedAtMs != prev.snapshot.GeneratedAtMs || snap.ExpiresAtMs != prev.snapshot.ExpiresAtMs {
							err := fmt.Errorf(
								"policy snapshot publicationVersion %d metadata mismatch for revision %d; TTL refresh must advance publicationVersion",
								snap.PublicationVersion, snap.Revision,
							)
							msg := err.Error()
							s.lastRefreshErr.Store(&msg)
							s.applyMu.Unlock()
							return err
						}
					}
				}
				if snap.GeneratedAtMs < prev.snapshot.GeneratedAtMs {
					err := fmt.Errorf("policy snapshot generatedAtMs %d regressed for revision %d (current %d)", snap.GeneratedAtMs, snap.Revision, prev.snapshot.GeneratedAtMs)
					msg := err.Error()
					s.lastRefreshErr.Store(&msg)
					s.applyMu.Unlock()
					return err
				}
			}
		} else {
			epochIncreased = true
		}
	}
	durableMetaActive := s.durableState != nil && s.durableState.isMetaActive()
	if epochIncreased && !durableMetaActive {
		clockReset = true
	}
	snapshotChanged := prev == nil ||
		snap.Revision != prev.snapshot.Revision ||
		snap.RestoreEpoch != prev.snapshot.RestoreEpoch ||
		snap.InstallationID != prev.snapshot.InstallationID ||
		snap.Generation != prev.snapshot.Generation
	dynamicStateChanged := prev != nil && !snapshotChanged &&
		hasDynamicPolicyStateChanged(prev, snap, globalLimits, poolsByID, byDigest)
	takeTransitionLock := snapshotChanged || dynamicStateChanged || epochIncreased || s.quotaStateVersion == 0 ||
		(s.durableState != nil && s.durableState.needsScopeOrEpochTransition(snap))
	if takeTransitionLock {
		s.quotaTransitionMu.Lock()
	}
	allowRetainPrune := s.rollbackErr.Load() == nil
	if s.durableState != nil {
		durableRuntimeReset, durableClockReset, isRollback, durableAllowRetain, err := s.durableState.checkAndSyncSnapshotWithRetain(
			snap, nowMs, keepDurableKeys, keepQuotaKeys, retainIdx,
		)
		if err != nil {
			if isRollback {
				s.setRollbackFaultMem(err)
			}
			if durableRuntimeReset {
				s.runtimeQuota.resetAll()
				s.quotaStateVersion++
			}
			if durableClockReset {
				s.clockHighWaterMs.Store(nowMs)
			}
			if takeTransitionLock {
				s.quotaTransitionMu.Unlock()
			}
			msg := err.Error()
			s.lastRefreshErr.Store(&msg)
			s.applyMu.Unlock()
			if isRollback || s.hasRollbackFault() {
				s.limiter.wakeAllQueued()
				s.revokeIneligibleConnectionsAndRequests()
			}
			return err
		}
		if !durableAllowRetain {
			allowRetainPrune = false
		}
		if durableRuntimeReset {
			runtimeReset = true
		}
		if durableClockReset {
			clockReset = true
		}
	}
	if snapshotChanged || dynamicStateChanged || epochIncreased || runtimeReset || clockReset || s.quotaStateVersion == 0 {
		s.quotaStateVersion++
	}
	if s.scopeEpoch.Load() == 0 {
		s.scopeEpoch.Store(1)
	}
	if runtimeReset || epochIncreased {
		s.runtimeQuota.resetAll()
		s.scopeEpoch.Add(1)
	} else if (snapshotChanged || dynamicStateChanged) && allowRetainPrune {
		s.runtimeQuota.pruneKeys(keepQuotaKeys, keepDurableKeys, retainIdx)
	}
	epoch := s.scopeEpoch.Load()
	useMonoElapsed := !s.customClock || s.monoNow != nil
	var appliedMono time.Time
	if useMonoElapsed {
		appliedMono = s.monoClock()
	}
	next := &compiledPolicySnapshot{
		snapshot:       snap,
		installationID: snap.InstallationID,
		generation:     snap.Generation,
		restoreEpoch:   snap.RestoreEpoch,
		stateVersion:   s.quotaStateVersion,
		appliedAt:      now,
		appliedWallMs:  nowMs,
		appliedMono:    appliedMono,
		useMonoElapsed: useMonoElapsed,
		scopeEpoch:     epoch,
		globalAccess:   compiledGlobalAcc,
		globalLimits:   globalLimits,
		poolsByID:      poolsByID,
		byDigest:       byDigest,
	}
	next.maxObservedWallMs.Store(nowMs)
	s.limiter.reconcileGlobalTraffic(globalLimits, epoch, uint64(snap.Revision), now)
	s.limiter.reconcileGlobalIPs(epoch, globalLimits, uint64(snap.Revision), now)
	s.limiter.reconcileKeys(keyConfigs, epoch, uint64(snap.Revision), now)
	s.limiter.reconcileModels(modelConfigs, epoch, uint64(snap.Revision), now)
	s.limiter.reconcileInvalidKeys(epoch, globalLimits.InvalidKeyRPM, globalLimits.InvalidKeyBurst, uint64(snap.Revision), now)
	s.limiter.reconcileAnomalyIPBan(next.globalAccess.anomalyIPBan, epoch, uint64(snap.Revision), now)
	if s.beforeApplyPublish != nil {
		s.beforeApplyPublish()
	}
	s.current.Store(next)
	if clockReset {
		s.clockHighWaterMs.Store(nowMs)
	} else {
		hwm := nowMs
		if s.durableState != nil {
			hwm = max(hwm, s.durableState.clockHighWater())
		}
		advanceAtomicMax(&s.clockHighWaterMs, hwm)
	}
	if s.durableState != nil {
		s.durableState.syncPendingRevisionBarrierAfterPublish(
			next.installationID,
			next.generation,
			next.restoreEpoch,
			next.snapshot.Revision,
		)
	}
	if takeTransitionLock {
		s.quotaTransitionMu.Unlock()
	}
	if s.durableState != nil {
		if s.durableState.hasRollbackError() {
			if s.rollbackErr.Load() == nil {
				if msg := s.durableState.rollbackErrorString(); msg != "" {
					s.rollbackErr.Store(&msg)
				}
			}
		} else {
			s.clearRollbackFault()
		}
	} else if epochIncreased || prev == nil {
		s.clearRollbackFault()
	}
	s.lastRefreshErr.Store(nil)
	revoked := collectRevokedDigests(prev, next, nowMs)
	s.applyMu.Unlock()
	s.limiter.wakeAllQueued()
	s.hookMu.RLock()
	revokeHook := s.onRevoke
	connCheckHook := s.onConnCheck
	httpReqCheckHook := s.onHTTPReqCheck
	httpReqMetaCheckHook := s.onHTTPReqMetaCheck
	s.hookMu.RUnlock()
	if len(revoked) > 0 && revokeHook != nil {
		revokeHook(revoked)
	}
	if connCheckHook != nil {
		connCheckHook(s.IsTrackedWSConnActive)
	}
	if httpReqCheckHook != nil {
		httpReqCheckHook(s.IsTrackedHTTPRequestActive)
	}
	if httpReqMetaCheckHook != nil {
		httpReqMetaCheckHook(s.isTrackedHTTPRequestActiveWithMeta)
	}
	return nil
}

// Refresh fetches one snapshot from the configured fetcher and applies it.
func (s *PolicyStore) Refresh(ctx context.Context) error {
	return s.refreshWithContext(ctx, false)
}

func (s *PolicyStore) refreshWithContext(ctx context.Context, cancelWithParent bool) error {
	if s == nil || s.fetch == nil {
		err := errors.New("policy store fetcher not configured")
		s.recordRefreshFailure(err)
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.syncExpectedScope()
	parent := ctx
	if !cancelWithParent {
		parent = context.WithoutCancel(ctx)
	}
	queryCtx, cancel := context.WithTimeout(parent, s.queryTimeout)
	defer cancel()
	snap, err := s.fetch(queryCtx)
	if err != nil {
		if cancelWithParent && ctx.Err() != nil {
			return ctx.Err()
		}
		s.recordRefreshFailure(err)
		return err
	}
	if cancelWithParent && ctx.Err() != nil {
		return ctx.Err()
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
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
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
			if ctx.Err() != nil {
				return
			}
			_ = s.refreshWithContext(ctx, true)
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					if ctx.Err() != nil {
						return
					}
					_ = s.refreshWithContext(ctx, true)
				case <-s.refreshTriggerCh:
					if ctx.Err() != nil {
						return
					}
					_ = s.refreshWithContext(ctx, true)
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
				if ctx.Err() != nil {
					return
				}
				now := s.now()
				s.hookMu.RLock()
				sweep := s.onSweep
				s.hookMu.RUnlock()
				if sweep != nil {
					sweep()
				}
				if compiled := s.current.Load(); compiled != nil {
					expiryNowMs := compiled.effectiveExpiryNowMs(now, s.monoClock)
					if hasElapsedSoftHoldResumeAt(compiled, expiryNowMs) {
						s.triggerAutoRefresh()
					}
				}
				s.limiter.maybeSweepIdle(now)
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
	if s.hasRollbackFault() {
		return false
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
	expiryNowMs := compiled.effectiveExpiryNowMs(s.now(), s.monoClock)
	if expiryNowMs >= compiled.snapshot.ExpiresAtMs {
		return false
	}
	ck, ok := compiled.byDigest[digest]
	if !ok {
		return !requireKnown && !s.failClosedOnUnknown
	}
	return isCompiledKeyWebSocketEligibleAt(ck, expiryNowMs)
}

// IsTrackedWSConnActive checks whether an active WebSocket connection remains eligible
// given its client IP, endpoint/protocol metadata, and optional API key digest.
func (s *PolicyStore) IsTrackedWSConnActive(
	clientIP string,
	protocol string,
	reqPath string,
	specialUngoverned bool,
	digest string,
	requireKnown bool,
) bool {
	if s == nil {
		return true
	}
	if s.hasRollbackFault() {
		return false
	}
	if !s.allowsDefaultGlobalIP(clientIP) {
		return false
	}
	now := s.now()
	if s.limiter != nil && s.limiter.isIPBanned(clientIP, s.scopeEpoch.Load(), now) {
		return false
	}
	compiled := s.current.Load()
	if compiled == nil {
		return !requireKnown && !s.failClosedOnEmpty
	}
	expectedInst, expectedGen := s.resolveExpectedScope()
	if expectedInst != "" && compiled.snapshot.InstallationID != expectedInst {
		return false
	}
	if expectedGen != "" && compiled.snapshot.Generation != expectedGen {
		return false
	}
	expiryNowMs := compiled.effectiveExpiryNowMs(now, s.monoClock)
	if expiryNowMs >= compiled.snapshot.ExpiresAtMs {
		return false
	}
	if compiled.globalAccess.ipAccess != nil && !compiled.globalAccess.ipAccess.allowsIP(clientIP) {
		return false
	}
	if compiled.globalAccess.endpointAccess != nil && !compiled.globalAccess.endpointAccess.allowsPathAndProtocol(reqPath, protocol, specialUngoverned) {
		return false
	}
	if compiled.globalAccess.scheduleAccess != nil && !compiled.globalAccess.scheduleAccess.allowsAt(now) {
		return false
	}
	if digest == "" {
		return !requireKnown && !s.failClosedOnUnknown && !s.failClosedOnEmpty
	}
	ck, ok := compiled.byDigest[digest]
	if !ok {
		return !requireKnown && !s.failClosedOnUnknown
	}
	if !isCompiledKeyWebSocketEligibleAt(ck, expiryNowMs) {
		return false
	}
	if ck.ipAccess != nil && !ck.ipAccess.allowsIP(clientIP) {
		return false
	}
	if ck.endpointAccess != nil && !ck.endpointAccess.allowsPathAndProtocol(reqPath, protocol, specialUngoverned) {
		return false
	}
	if ck.scheduleAccess != nil && !ck.scheduleAccess.allowsAt(now) {
		return false
	}
	return true
}

func isModelCatalogListPath(reqPath string) bool {
	return reqPath == "/v1/models" || reqPath == "/v1beta/models"
}

// IsTrackedHTTPRequestActive checks whether an in-flight HTTP or SSE request
// remains eligible under the active PolicySnapshot and live security state.
func (s *PolicyStore) IsTrackedHTTPRequestActive(
	clientIP string,
	protocol string,
	reqPath string,
	requestedModel string,
	specialUngoverned bool,
	digest string,
	requireKnown bool,
) bool {
	return s.isTrackedHTTPRequestActiveWithMeta(
		clientIP,
		protocol,
		reqPath,
		requestedModel,
		specialUngoverned,
		false,
		nil,
		digest,
		requireKnown,
	)
}

func (s *PolicyStore) isTrackedHTTPRequestActiveWithMeta(
	clientIP string,
	protocol string,
	reqPath string,
	requestedModel string,
	specialUngoverned bool,
	isCatalogList bool,
	boundACL *compiledModelAccess,
	digest string,
	requireKnown bool,
) bool {
	if s == nil {
		return true
	}
	if s.hasRollbackFault() {
		return false
	}
	if !s.allowsDefaultGlobalIP(clientIP) {
		return false
	}
	now := s.now()
	if s.limiter != nil && s.limiter.isIPBanned(clientIP, s.scopeEpoch.Load(), now) {
		return false
	}
	compiled := s.current.Load()
	if compiled == nil {
		return !requireKnown && !s.failClosedOnEmpty
	}
	expectedInst, expectedGen := s.resolveExpectedScope()
	if expectedInst != "" && compiled.snapshot.InstallationID != expectedInst {
		return false
	}
	if expectedGen != "" && compiled.snapshot.Generation != expectedGen {
		return false
	}
	expiryNowMs := compiled.effectiveExpiryNowMs(now, s.monoClock)
	if expiryNowMs >= compiled.snapshot.ExpiresAtMs {
		return false
	}
	if compiled.globalAccess.ipAccess != nil && !compiled.globalAccess.ipAccess.allowsIP(clientIP) {
		return false
	}
	if compiled.globalAccess.endpointAccess != nil && !compiled.globalAccess.endpointAccess.allowsPathAndProtocol(reqPath, protocol, specialUngoverned) {
		return false
	}
	if compiled.globalAccess.scheduleAccess != nil && !compiled.globalAccess.scheduleAccess.allowsAt(now) {
		return false
	}
	if digest == "" {
		return !requireKnown && !s.failClosedOnUnknown && !s.failClosedOnEmpty
	}
	ck, ok := compiled.byDigest[digest]
	if !ok {
		return !requireKnown && !s.failClosedOnUnknown
	}
	if !isEntryActiveAt(ck.entry, expiryNowMs) {
		return false
	}
	if ck.ipAccess != nil && !ck.ipAccess.allowsIP(clientIP) {
		return false
	}
	if ck.endpointAccess != nil && !ck.endpointAccess.allowsPathAndProtocol(reqPath, protocol, specialUngoverned) {
		return false
	}
	if ck.scheduleAccess != nil && !ck.scheduleAccess.allowsAt(now) {
		return false
	}
	canonModel := requestedModel
	if canonModel != "" {
		if cm, _, err := canonicalizeRequestModelWithOptions(canonModel, endpointKindForJSONPath(reqPath), true, s.reservedModelPrefixes, false); err == nil {
			canonModel = cm
		} else {
			canonModel = ""
		}
	}
	if hasBlockingSoftHoldForHTTPRequestAt(ck, canonModel, isCatalogList, expiryNowMs) {
		return false
	}
	if specialUngoverned && hasActiveModelScopedSoftHoldAt(ck, expiryNowMs) {
		return false
	}
	if ck.modelAccess != nil {
		if specialUngoverned {
			return false
		}
		if requestedModel != "" {
			allowed, _ := ck.modelAccess.allowsModelForEndpoint(requestedModel, endpointKindForJSONPath(reqPath), s.reservedModelPrefixes)
			if !allowed {
				return false
			}
		} else if isCatalogList {
			if boundACL == nil || !boundACL.equivalentTo(ck.modelAccess) {
				return false
			}
		} else {
			return false
		}
	}
	return true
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
type bufferedRequestBody struct {
	saved         []byte
	captured      bool
	budgetRelease func()
}

func (b *bufferedRequestBody) setBudgetRelease(fn func()) {
	if b == nil {
		return
	}
	if b.budgetRelease != nil {
		b.budgetRelease()
	}
	b.budgetRelease = fn
}

func (b *bufferedRequestBody) takeBudgetRelease() func() {
	if b == nil {
		return nil
	}
	fn := b.budgetRelease
	b.budgetRelease = nil
	return fn
}

func (b *bufferedRequestBody) release() {
	if b == nil || b.budgetRelease == nil {
		return
	}
	fn := b.budgetRelease
	b.budgetRelease = nil
	fn()
}
func (b *bufferedRequestBody) restoreRequestBody(r *http.Request) {
	if b == nil || !b.captured || r == nil {
		return
	}
	if len(b.saved) == 0 {
		r.Body = http.NoBody
		r.ContentLength = 0
		r.GetBody = func() (io.ReadCloser, error) { return http.NoBody, nil }
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(b.saved))
	r.ContentLength = int64(len(b.saved))
	r.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(b.saved)), nil
	}
}

type evaluateQueueHint struct {
	scopeKey  string
	scopeCap  int
	globalCap int
	timeoutMs int
	seq       queueSeqSnapshot
	hasSeq    bool
}

func resolveQueueHintForDenial(
	r *http.Request,
	errorCode string,
	queueable bool,
	queueScope string,
	queueSeq queueSeqSnapshot,
	globalLimits GlobalTrafficLimits,
	keyTraffic *KeyTrafficLimits,
) *evaluateQueueHint {
	if !queueable || queueScope == "" || isTrueWebSocketUpgrade(r) {
		return nil
	}
	if isSafeSpecialUngovernedRequest(r) {
		return nil
	}
	switch errorCode {
	case "global_concurrency_limit_exceeded", "global_ip_concurrency_exceeded":
		if globalLimits.QueueMaxDepth > 0 && globalLimits.QueueTimeoutMs > 0 {
			return &evaluateQueueHint{
				scopeKey:  queueScope,
				scopeCap:  globalLimits.QueueMaxDepth,
				globalCap: globalLimits.QueueMaxDepth,
				timeoutMs: globalLimits.QueueTimeoutMs,
				seq:       queueSeq,
				hasSeq:    true,
			}
		}
	case "concurrency_limit_exceeded", "model_concurrency_exceeded":
		if keyTraffic != nil && keyTraffic.QueueMaxDepth > 0 && keyTraffic.QueueTimeoutMs > 0 {
			return &evaluateQueueHint{
				scopeKey:  queueScope,
				scopeCap:  keyTraffic.QueueMaxDepth,
				globalCap: globalLimits.QueueMaxDepth,
				timeoutMs: keyTraffic.QueueTimeoutMs,
				seq:       queueSeq,
				hasSeq:    true,
			}
		}
	}
	return nil
}

func isConcurrencyDenialError(code string) bool {
	switch code {
	case "concurrency_limit_exceeded",
		"model_concurrency_exceeded",
		"global_concurrency_limit_exceeded",
		"global_ip_concurrency_exceeded":
		return true
	default:
		return false
	}
}

func (s *PolicyStore) EvaluateRequest(r *http.Request) PolicyDecision {
	if s == nil {
		return PolicyDecision{Allowed: true}
	}
	var retryBody bufferedRequestBody
	defer retryBody.release()
	var lastStaleQuota bool
	var queueDeadline time.Time
	staleAttempts := 0
	usedQueueFastRetry := false
	lastQueueScope := ""
	for {
		decision, staleRevision, staleQuota, queueHint := s.evaluateRequestOnce(r, &retryBody)
		if staleRevision {
			lastStaleQuota = staleQuota
			retryBody.restoreRequestBody(r)
			staleAttempts++
			if staleAttempts >= maxEvaluateStaleRetries {
				break
			}
			// Fence on applyMu until any in-progress Apply / BindScope publishes s.current.
			s.applyMu.Lock()
			s.applyMu.Unlock()
			continue
		}
		staleAttempts = 0
		if decision.Allowed || queueHint == nil || s.limiter == nil {
			if decision.Allowed {
				decision.Release = combineReleaseFuncs(decision.Release, retryBody.takeBudgetRelease())
			} else if s.limiter != nil && isConcurrencyDenialError(decision.ErrorCode) {
				s.limiter.rejectedConcurrency.Add(1)
			}
			return decision
		}
		wallNow := time.Now()
		newDeadline := wallNow.Add(time.Duration(queueHint.timeoutMs) * time.Millisecond)
		if queueDeadline.IsZero() || newDeadline.Before(queueDeadline) {
			queueDeadline = newDeadline
		}
		remaining := queueDeadline.Sub(wallNow)
		retryBody.restoreRequestBody(r)
		var ctx context.Context
		if r != nil {
			ctx = r.Context()
		}
		if queueHint.scopeKey != lastQueueScope {
			usedQueueFastRetry = false
			lastQueueScope = queueHint.scopeKey
		}
		var seqPtr *queueSeqSnapshot
		if queueHint.hasSeq && !usedQueueFastRetry {
			seqCopy := queueHint.seq
			seqPtr = &seqCopy
		}
		waitStatus := s.limiter.waitForQueueSlot(ctx, queueHint.scopeKey, queueHint.scopeCap, queueHint.globalCap, remaining, seqPtr)
		switch waitStatus {
		case queueWaitRetryFast:
			usedQueueFastRetry = true
			continue
		case queueWaitWoken:
			usedQueueFastRetry = false
			continue
		case queueWaitFull:
			return PolicyDecision{
				Allowed:           false,
				StatusCode:        http.StatusTooManyRequests,
				ErrorCode:         "queue_full",
				Message:           "request queue is full",
				RuleID:            decision.RuleID,
				PolicyRevision:    decision.PolicyRevision,
				RetryAfterSeconds: 1,
				RequestedModel:    decision.RequestedModel,
				KeyID:             decision.KeyID,
				KeyDigest:         decision.KeyDigest,
				Revision:          decision.Revision,
			}
		case queueWaitTimedOut:
			return PolicyDecision{
				Allowed:           false,
				StatusCode:        http.StatusTooManyRequests,
				ErrorCode:         "queue_timeout",
				Message:           "request timed out waiting in queue",
				RuleID:            decision.RuleID,
				PolicyRevision:    decision.PolicyRevision,
				RetryAfterSeconds: 1,
				RequestedModel:    decision.RequestedModel,
				KeyID:             decision.KeyID,
				KeyDigest:         decision.KeyDigest,
				Revision:          decision.Revision,
			}
		case queueWaitCanceled:
			return PolicyDecision{
				Allowed:        false,
				StatusCode:     http.StatusRequestTimeout,
				ErrorCode:      "queue_canceled",
				Message:        "request canceled while waiting in queue",
				RuleID:         decision.RuleID,
				PolicyRevision: decision.PolicyRevision,
				RequestedModel: decision.RequestedModel,
				KeyID:          decision.KeyID,
				KeyDigest:      decision.KeyDigest,
				Revision:       decision.Revision,
			}
		default:
			return decision
		}
	}
	if lastStaleQuota {
		return PolicyDecision{
			Allowed:    false,
			StatusCode: http.StatusServiceUnavailable,
			ErrorCode:  "policy_generation_mismatch",
			Message:    "governance policy revision transitioned; retry",
		}
	}
	return PolicyDecision{
		Allowed:    false,
		StatusCode: http.StatusServiceUnavailable,
		ErrorCode:  "policy_snapshot_stale",
		Message:    "governance policy snapshot updating; retry",
	}
}

func combineReleaseFuncs(a, b func()) func() {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			a()
			b()
		})
	}
}

func (s *PolicyStore) allowsDefaultGlobalIP(clientIP string) bool {
	if s == nil {
		return true
	}
	if len(s.defaultGlobalIPDenylist) == 0 && len(s.defaultGlobalIPAllowlist) == 0 {
		return true
	}
	addr, ok := parseRequestIP(clientIP)
	if !ok || !addr.IsValid() {
		return false
	}
	addr = addr.Unmap()
	for _, p := range s.defaultGlobalIPDenylist {
		if p.Contains(addr) {
			return false
		}
	}
	if len(s.defaultGlobalIPAllowlist) > 0 {
		for _, p := range s.defaultGlobalIPAllowlist {
			if p.Contains(addr) {
				return true
			}
		}
		return false
	}
	return true
}

func (s *PolicyStore) evaluateRequestOnce(r *http.Request, retryBody *bufferedRequestBody) (PolicyDecision, bool, bool, *evaluateQueueHint) {
	compiled := s.current.Load()
	if compiled == nil {
		if s.hasRollbackFault() {
			return s.rollbackFaultDecision("", "", 0, nil), false, false, nil
		}
		if s.failClosedOnEmpty {
			return PolicyDecision{
				Allowed:    false,
				StatusCode: http.StatusServiceUnavailable,
				ErrorCode:  "policy_snapshot_unavailable",
				Message:    "governance policy snapshot unavailable",
			}, false, false, nil
		}
		if s.durableState != nil && s.durableState.hasPendingRevisionBarrier() {
			return s.pendingRevisionBarrierDecision("", "", 0, nil), false, false, nil
		}
		now := s.now()
		clientIP := ResolveClientIP(r, s.trustedProxies)
		if !s.allowsDefaultGlobalIP(clientIP) {
			s.rejectedIPACL.Add(1)
			return PolicyDecision{
				Allowed:    false,
				StatusCode: http.StatusForbidden,
				ErrorCode:  "global_ip_denied",
				Message:    "client IP is denied by global IP access policy",
			}, false, false, nil
		}
		var ipRelease func()
		if s.limiter != nil {
			ipRes := s.limiter.acquireGlobalIPSlots(clientIP, s.defaultGlobalTraffic, 0, 0, time.Time{}, now)
			if ipRes.staleRevision {
				return PolicyDecision{}, true, false, nil
			}
			if !ipRes.allowed {
				hint := resolveQueueHintForDenial(r, ipRes.errorCode, ipRes.queueable, ipRes.queueScope, ipRes.queueSeq, s.defaultGlobalTraffic, nil)
				return PolicyDecision{
					Allowed:           false,
					StatusCode:        ipRes.statusCode,
					ErrorCode:         ipRes.errorCode,
					Message:           ipRes.message,
					RetryAfterSeconds: ipRes.retryAfterSeconds,
				}, false, false, hint
			}
			ipRelease = ipRes.release
		}
		admitted := false
		defer func() {
			if !admitted && ipRelease != nil {
				ipRelease()
			}
		}()
		dec, stale, hint := s.admitTraffic(r, nil, clientIP, s.defaultGlobalTraffic, "", "", nil, 0, 0, time.Time{}, now)
		if stale || !dec.Allowed {
			return dec, stale, false, hint
		}
		admitted = true
		dec.Release = combineReleaseFuncs(dec.Release, ipRelease)
		return dec, false, false, nil
	}
	expectedInst, expectedGen := s.resolveExpectedScope()
	if expectedInst != "" && compiled.snapshot.InstallationID != expectedInst {
		return PolicyDecision{
			Allowed:    false,
			StatusCode: http.StatusServiceUnavailable,
			ErrorCode:  "policy_installation_mismatch",
			Message:    "governance policy snapshot installation mismatch",
		}, false, false, nil
	}
	if expectedGen != "" && compiled.snapshot.Generation != expectedGen {
		return PolicyDecision{
			Allowed:    false,
			StatusCode: http.StatusServiceUnavailable,
			ErrorCode:  "policy_generation_mismatch",
			Message:    "governance policy snapshot generation mismatch",
		}, false, false, nil
	}
	now := s.now()
	expiryNowMs := compiled.effectiveExpiryNowMs(now, s.monoClock)
	if expiryNowMs >= compiled.snapshot.ExpiresAtMs {
		return PolicyDecision{
			Allowed:    false,
			StatusCode: http.StatusServiceUnavailable,
			ErrorCode:  "policy_snapshot_expired",
			Message:    "governance policy snapshot has expired",
		}, false, false, nil
	}

	snapshotRevision := compiled.snapshot.Revision
	if s.hasRollbackFault() {
		var keyID, keyDigest string
		var ck *compiledKeyEntry
		if rawKey, ambiguous := ExtractClientAPIKeyStrict(r); !ambiguous && rawKey != "" {
			keyDigest = HashAPIKey(rawKey)
			if entryCK, ok := compiled.byDigest[keyDigest]; ok && entryCK.entry.Lifecycle == KeyLifecycleActive {
				ck = entryCK
				keyID = entryCK.entry.KeyID
			}
		}
		return s.rollbackFaultDecision(keyID, keyDigest, snapshotRevision, ck), false, false, nil
	}
	if s.durableState != nil && s.durableState.hasPendingRevisionBarrier() {
		var keyID, keyDigest string
		var ck *compiledKeyEntry
		if rawKey, ambiguous := ExtractClientAPIKeyStrict(r); !ambiguous && rawKey != "" {
			keyDigest = HashAPIKey(rawKey)
			if entryCK, ok := compiled.byDigest[keyDigest]; ok && entryCK.entry.Lifecycle == KeyLifecycleActive {
				ck = entryCK
				keyID = entryCK.entry.KeyID
			}
		}
		return s.pendingRevisionBarrierDecision(keyID, keyDigest, snapshotRevision, ck), false, false, nil
	}
	var rev uint64
	if snapshotRevision > 0 {
		rev = uint64(snapshotRevision)
	}
	globalLimits := mergeGlobalTrafficLimits(s.defaultGlobalTraffic, compiled.snapshot.GlobalTraffic)
	clientIP, proxyUntrustedFallback := ResolveClientIPWithMeta(r, s.trustedProxies)
	// Step 1: Global IP ACL -> SE-04 Temp IP Ban -> Global Endpoint/Protocol ACL -> Global Schedule ACL.
	if !s.allowsDefaultGlobalIP(clientIP) {
		s.rejectedIPACL.Add(1)
		return PolicyDecision{
			Allowed:    false,
			StatusCode: http.StatusForbidden,
			ErrorCode:  "global_ip_denied",
			Message:    "client IP is denied by global IP access policy",
			Revision:   snapshotRevision,
		}, false, false, nil
	}
	if compiled.globalAccess.ipAccess != nil && !compiled.globalAccess.ipAccess.allowsIP(clientIP) {
		s.rejectedIPACL.Add(1)
		return PolicyDecision{
			Allowed:    false,
			StatusCode: http.StatusForbidden,
			ErrorCode:  "global_ip_denied",
			Message:    "client IP is denied by global IP access policy",
			RuleID:     compiled.globalAccess.ipAccess.ruleID,
			Revision:   snapshotRevision,
		}, false, false, nil
	}
	if !proxyUntrustedFallback &&
		s.limiter != nil &&
		compiled.globalAccess.anomalyIPBan != nil &&
		compiled.globalAccess.anomalyIPBan.enabled &&
		!compiled.globalAccess.anomalyIPBan.isExemptIP(clientIP) {
		if banned, retryAfter, ruleID := s.limiter.checkIPBanned(clientIP, compiled.scopeEpoch, now); banned {
			s.rejectedTempIPBan.Add(1)
			if ruleID == "" {
				ruleID = compiled.globalAccess.anomalyIPBan.ruleID
			}
			return PolicyDecision{
				Allowed:           false,
				StatusCode:        http.StatusTooManyRequests,
				ErrorCode:         "ip_temporarily_banned",
				Message:           "client IP is temporarily banned due to repeated authentication failures",
				RuleID:            ruleID,
				RetryAfterSeconds: retryAfter,
				Revision:          snapshotRevision,
			}, false, false, nil
		}
	}
	if compiled.globalAccess.endpointAccess != nil && !compiled.globalAccess.endpointAccess.allowsRequest(r) {
		s.rejectedEndpointACL.Add(1)
		return PolicyDecision{
			Allowed:    false,
			StatusCode: http.StatusForbidden,
			ErrorCode:  "global_endpoint_denied",
			Message:    "request endpoint or protocol is denied by global endpoint access policy",
			RuleID:     compiled.globalAccess.endpointAccess.ruleID,
			Revision:   snapshotRevision,
		}, false, false, nil
	}
	if compiled.globalAccess.scheduleAccess != nil && !compiled.globalAccess.scheduleAccess.allowsAt(now) {
		s.rejectedScheduleACL.Add(1)
		return PolicyDecision{
			Allowed:    false,
			StatusCode: http.StatusForbidden,
			ErrorCode:  "global_schedule_denied",
			Message:    "request is outside allowed global schedule window",
			RuleID:     compiled.globalAccess.scheduleAccess.ruleID,
			Revision:   snapshotRevision,
		}, false, false, nil
	}

	// Step 2: Global Per-IP Limiter (ipRpm / ipRps / ipMaxConcurrent).
	var ipRelease func()
	if s.limiter != nil {
		ipRes := s.limiter.acquireGlobalIPSlots(clientIP, globalLimits, compiled.scopeEpoch, rev, compiled.appliedAt, now)
		if ipRes.staleRevision {
			return PolicyDecision{}, true, false, nil
		}
		if !ipRes.allowed {
			hint := resolveQueueHintForDenial(r, ipRes.errorCode, ipRes.queueable, ipRes.queueScope, ipRes.queueSeq, globalLimits, nil)
			return PolicyDecision{
				Allowed:           false,
				StatusCode:        ipRes.statusCode,
				ErrorCode:         ipRes.errorCode,
				Message:           ipRes.message,
				RetryAfterSeconds: ipRes.retryAfterSeconds,
				Revision:          snapshotRevision,
			}, false, false, hint
		}
		ipRelease = ipRes.release
	}
	admitted := false
	defer func() {
		if !admitted && ipRelease != nil {
			ipRelease()
		}
	}()

	// Step 3: API Key Auth & Lifecycle.
	rawKey, ambiguous := ExtractClientAPIKeyStrict(r)
	if ambiguous {
		dec, stale := s.rejectInvalidKeyWithContext(r, compiled, clientIP, proxyUntrustedFallback, globalLimits, compiled.scopeEpoch, snapshotRevision, compiled.appliedAt, now, PolicyDecision{
			Allowed:    false,
			StatusCode: http.StatusUnauthorized,
			ErrorCode:  "client_key_ambiguous",
			Message:    "conflicting API key credentials provided",
		})
		return dec, stale, false, nil
	}
	if rawKey == "" {
		if s.failClosedOnUnknown || s.failClosedOnEmpty {
			return PolicyDecision{
				Allowed:    false,
				StatusCode: http.StatusUnauthorized,
				ErrorCode:  "client_key_missing",
				Message:    "API key is required",
			}, false, false, nil
		}
		if s.durableState != nil && s.durableState.hasPendingRevisionBarrier() {
			return s.pendingRevisionBarrierDecision("", "", snapshotRevision, nil), false, false, nil
		}
		dec, stale, hint := s.admitTraffic(r, compiled, clientIP, globalLimits, "", "", nil, compiled.scopeEpoch, snapshotRevision, compiled.appliedAt, now)
		if stale || !dec.Allowed {
			return dec, stale, false, hint
		}
		admitted = true
		dec.Release = combineReleaseFuncs(dec.Release, ipRelease)
		return dec, false, false, nil
	}
	digest := HashAPIKey(rawKey)
	ck, ok := compiled.byDigest[digest]
	if !ok {
		if s.failClosedOnUnknown {
			dec, stale := s.rejectInvalidKeyWithContext(r, compiled, clientIP, proxyUntrustedFallback, globalLimits, compiled.scopeEpoch, snapshotRevision, compiled.appliedAt, now, PolicyDecision{
				Allowed:    false,
				StatusCode: http.StatusUnauthorized,
				ErrorCode:  "client_key_unknown",
				Message:    "API key is not recognized",
			})
			return dec, stale, false, nil
		}
		if s.durableState != nil && s.durableState.hasPendingRevisionBarrier() {
			return s.pendingRevisionBarrierDecision("", digest, snapshotRevision, nil), false, false, nil
		}
		dec, stale, hint := s.admitTraffic(r, compiled, clientIP, globalLimits, "", digest, nil, compiled.scopeEpoch, snapshotRevision, compiled.appliedAt, now)
		if stale || !dec.Allowed {
			return dec, stale, false, hint
		}
		admitted = true
		dec.Release = combineReleaseFuncs(dec.Release, ipRelease)
		return dec, false, false, nil
	}
	entry := ck.entry
	switch entry.Lifecycle {
	case KeyLifecyclePaused:
		return PolicyDecision{
			Allowed:    false,
			StatusCode: http.StatusForbidden,
			ErrorCode:  "client_key_paused",
			Message:    "API key is paused",
		}, false, false, nil
	case KeyLifecycleRevoked:
		dec, stale := s.rejectInvalidKeyWithContext(r, compiled, clientIP, proxyUntrustedFallback, globalLimits, compiled.scopeEpoch, snapshotRevision, compiled.appliedAt, now, PolicyDecision{
			Allowed:    false,
			StatusCode: http.StatusForbidden,
			ErrorCode:  "client_key_revoked",
			Message:    "API key is revoked",
		})
		return dec, stale, false, nil
	case KeyLifecycleExpired:
		return PolicyDecision{
			Allowed:    false,
			StatusCode: http.StatusForbidden,
			ErrorCode:  "client_key_expired",
			Message:    "API key has expired",
		}, false, false, nil
	case KeyLifecycleActive:
		if entry.ExpiresAtMs > 0 && expiryNowMs >= entry.ExpiresAtMs {
			return PolicyDecision{
				Allowed:    false,
				StatusCode: http.StatusForbidden,
				ErrorCode:  "client_key_expired",
				Message:    "API key has expired",
			}, false, false, nil
		}
		dec, stale, staleQuota, hint := s.admitGovernedKey(r, clientIP, globalLimits, compiled, ck, now, expiryNowMs, retryBody)
		if stale || !dec.Allowed {
			return dec, stale, staleQuota, hint
		}
		admitted = true
		dec.validatedKey = rawKey
		dec.Release = combineReleaseFuncs(dec.Release, ipRelease)
		return dec, false, false, nil
	default:
		return PolicyDecision{
			Allowed:    false,
			StatusCode: http.StatusForbidden,
			ErrorCode:  "client_key_denied",
			Message:    "API key is not active",
		}, false, false, nil
	}
}

func (s *PolicyStore) pendingRevisionBarrierDecision(keyID, keyDigest string, snapshotRevision int64, ck *compiledKeyEntry) PolicyDecision {
	var poolID, ruleID string
	var policyRev int64
	if ck != nil {
		if ck.requestQuota != nil {
			for _, r := range ck.requestQuota.rules {
				if r.rule.Durability == QuotaDurabilityCrashDurable {
					ruleID = r.rule.RuleID
					policyRev = ck.requestQuota.policyRevision
					break
				}
			}
		}
		if ruleID == "" {
			for _, p := range ck.pools {
				for _, r := range p.requestQuota {
					if r.rule.Durability == QuotaDurabilityCrashDurable {
						poolID = p.poolID
						ruleID = r.rule.RuleID
						policyRev = p.poolRevision
						break
					}
				}
				if ruleID != "" {
					break
				}
			}
		}
		if ruleID == "" {
			poolID, ruleID, policyRev = firstHardRuleMeta(ck)
		}
	}
	return PolicyDecision{
		Allowed:        false,
		StatusCode:     http.StatusServiceUnavailable,
		ErrorCode:      "durable_quota_state_unavailable",
		Message:        "durable quota state revision sync pending",
		PoolID:         poolID,
		RuleID:         ruleID,
		PolicyRevision: policyRev,
		KeyID:          keyID,
		KeyDigest:      keyDigest,
		Revision:       snapshotRevision,
	}
}

func (s *PolicyStore) rollbackFaultDecision(keyID, keyDigest string, snapshotRevision int64, ck *compiledKeyEntry) PolicyDecision {
	var poolID, ruleID string
	var policyRev int64
	if ck != nil {
		if ck.requestQuota != nil {
			for _, r := range ck.requestQuota.rules {
				if r.rule.Durability == QuotaDurabilityCrashDurable {
					ruleID = r.rule.RuleID
					policyRev = ck.requestQuota.policyRevision
					break
				}
			}
		}
		if ruleID == "" {
			for _, p := range ck.pools {
				for _, r := range p.requestQuota {
					if r.rule.Durability == QuotaDurabilityCrashDurable {
						poolID = p.poolID
						ruleID = r.rule.RuleID
						policyRev = p.poolRevision
						break
					}
				}
				if ruleID != "" {
					break
				}
			}
		}
		if ruleID == "" {
			poolID, ruleID, policyRev = firstHardRuleMeta(ck)
		}
	}
	return PolicyDecision{
		Allowed:        false,
		StatusCode:     http.StatusServiceUnavailable,
		ErrorCode:      "durable_quota_state_unavailable",
		Message:        "durable quota state unavailable due to rollback detection",
		PoolID:         poolID,
		RuleID:         ruleID,
		PolicyRevision: policyRev,
		KeyID:          keyID,
		KeyDigest:      keyDigest,
		Revision:       snapshotRevision,
	}
}

func (s *PolicyStore) admitGovernedKey(
	r *http.Request,
	clientIP string,
	globalLimits GlobalTrafficLimits,
	compiled *compiledPolicySnapshot,
	ck *compiledKeyEntry,
	now time.Time,
	expiryNowMs int64,
	retryBody *bufferedRequestBody,
) (PolicyDecision, bool, bool, *evaluateQueueHint) {
	if s.hasRollbackFault() {
		var keyID, keyDigest string
		if ck != nil {
			keyID = ck.entry.KeyID
			keyDigest = ck.entry.KeyDigest
		}
		return s.rollbackFaultDecision(keyID, keyDigest, compiled.snapshot.Revision, ck), false, false, nil
	}
	if s.durableState != nil && s.durableState.hasPendingRevisionBarrier() {
		var keyID, keyDigest string
		if ck != nil {
			keyID = ck.entry.KeyID
			keyDigest = ck.entry.KeyDigest
		}
		return s.pendingRevisionBarrierDecision(keyID, keyDigest, compiled.snapshot.Revision, ck), false, false, nil
	}
	entry := ck.entry
	snapshotRevision := compiled.snapshot.Revision

	// Per-Key IP ACL + Per-Key Endpoint/Protocol ACL + Per-Key Schedule ACL.
	if ck.ipAccess != nil && !ck.ipAccess.allowsIP(clientIP) {
		s.rejectedIPACL.Add(1)
		return PolicyDecision{
			Allowed:        false,
			StatusCode:     http.StatusForbidden,
			ErrorCode:      "ip_access_denied",
			Message:        "client IP is denied by API key IP access policy",
			RuleID:         ck.ipAccess.ruleID,
			PolicyRevision: ck.ipAccess.policyRevision,
			KeyID:          entry.KeyID,
			KeyDigest:      entry.KeyDigest,
			Revision:       snapshotRevision,
		}, false, false, nil
	}
	if ck.endpointAccess != nil && !ck.endpointAccess.allowsRequest(r) {
		s.rejectedEndpointACL.Add(1)
		return PolicyDecision{
			Allowed:        false,
			StatusCode:     http.StatusForbidden,
			ErrorCode:      "endpoint_access_denied",
			Message:        "request endpoint or protocol is denied by API key endpoint access policy",
			RuleID:         ck.endpointAccess.ruleID,
			PolicyRevision: ck.endpointAccess.policyRevision,
			KeyID:          entry.KeyID,
			KeyDigest:      entry.KeyDigest,
			Revision:       snapshotRevision,
		}, false, false, nil
	}
	if ck.scheduleAccess != nil && !ck.scheduleAccess.allowsAt(now) {
		s.rejectedScheduleACL.Add(1)
		return PolicyDecision{
			Allowed:        false,
			StatusCode:     http.StatusForbidden,
			ErrorCode:      "schedule_access_denied",
			Message:        "request is outside allowed API key schedule window",
			RuleID:         ck.scheduleAccess.ruleID,
			PolicyRevision: ck.scheduleAccess.policyRevision,
			KeyID:          entry.KeyID,
			KeyDigest:      entry.KeyDigest,
			Revision:       snapshotRevision,
		}, false, false, nil
	}
	bodyLimit, bodyRuleID, bodyPolicyRev := effectiveBodyLimit(globalLimits.MaxRequestBodyBytes, entry.Traffic)
	if bodyLimit > 0 && r != nil && r.ContentLength > bodyLimit {
		s.recordBodyTooLarge()
		return PolicyDecision{
			Allowed:        false,
			StatusCode:     http.StatusRequestEntityTooLarge,
			ErrorCode:      "request_body_too_large",
			Message:        "request body exceeds configured limit",
			RuleID:         bodyRuleID,
			PolicyRevision: bodyPolicyRev,
			KeyID:          entry.KeyID,
			KeyDigest:      entry.KeyDigest,
			Revision:       snapshotRevision,
		}, false, false, nil
	}
	// Step 4: Model ACL & Canonical Model Extraction (before Soft Quota & Joint Traffic so
	// ACL/SoftQuota denials consume 0 tokens and ModelLimits sees the canonical model).
	var modelRes modelExtractionResult
	needModelExtraction := needsModelExtractionAt(ck, expiryNowMs)
	if ck.modelAccess == nil && needModelExtraction {
		if denied := s.evaluateNonModelSoftQuotaHolds(ck, expiryNowMs, snapshotRevision); denied != nil {
			return *denied, false, false, nil
		}
	}
	if needModelExtraction {
		needCanonical := ck.needsStaticCanonicalModel || hasActiveModelScopedSoftHoldAt(ck, expiryNowMs)
		var denied *PolicyDecision
		modelRes, denied = s.evaluateModelAccessAndExtract(
			r,
			ck.modelAccess,
			needCanonical,
			ck.hasAnyHardQuota,
			bodyLimit,
			bodyRuleID,
			bodyPolicyRev,
			entry.KeyID,
			entry.KeyDigest,
			snapshotRevision,
			retryBody,
		)
		if denied != nil {
			return *denied, false, false, nil
		}
	}
	// Reject compressed request bodies fail-closed whenever a body size limit is active
	// so gzip/zstd decompression at upstream CPA cannot bypass MaxRequestBodyBytes.
	if bodyLimit > 0 && r != nil && hasNonIdentityContentEncoding(r.Header) {
		return PolicyDecision{
			Allowed:        false,
			StatusCode:     http.StatusUnsupportedMediaType,
			ErrorCode:      "request_content_encoding_unsupported",
			Message:        "compressed request bodies are not supported when request body size limits are active",
			RuleID:         bodyRuleID,
			PolicyRevision: bodyPolicyRev,
			KeyID:          entry.KeyID,
			KeyDigest:      entry.KeyDigest,
			Revision:       snapshotRevision,
		}, false, false, nil
	}
	// Step 5: Soft Quota & Coverage Holds (personal + attached shared pools).
	if denied := s.evaluateSoftQuotaHolds(ck, modelRes.canonicalModel, modelRes.isCatalogList, isTrueWebSocketUpgrade(r), expiryNowMs, snapshotRevision); denied != nil {
		return *denied, false, false, nil
	}

	if ck.hasAnyHardQuota && isTrueWebSocketUpgrade(r) {
		firstHardPoolID, firstHardRuleID, firstHardPolicyRev := firstHardRuleMeta(ck)
		return PolicyDecision{
			Allowed:        false,
			StatusCode:     http.StatusForbidden,
			ErrorCode:      "governance_ws_unsupported_for_request_quota",
			Message:        "WebSocket upgrade is not supported for API keys with hard request quota rules",
			PoolID:         firstHardPoolID,
			RuleID:         firstHardRuleID,
			PolicyRevision: firstHardPolicyRev,
			KeyID:          entry.KeyID,
			KeyDigest:      entry.KeyDigest,
			Revision:       snapshotRevision,
		}, false, false, nil
	}
	// Step 6: Joint Traffic Limiter Slots (Global + Key + Per-Model Concurrency/WS).
	// RPM/RPS tokens are NOT deducted until Step 7 hard quota checks (or immediate
	// commit when !ck.hasAnyHardQuota) pass.
	var rev uint64
	if snapshotRevision > 0 {
		rev = uint64(snapshotRevision)
	}
	var modelSpec *ModelTrafficSpec
	if modelRes.canonicalModel != "" && len(ck.modelLimits) > 0 {
		if ms, ok := ck.modelLimits[modelRes.canonicalModel]; ok {
			msCopy := ms
			modelSpec = &msCopy
		}
	}
	trafficParams := jointTrafficParams{
		keyID:                       entry.KeyID,
		clientIP:                    clientIP,
		canonicalModel:              modelRes.canonicalModel,
		isWebSocket:                 isTrueWebSocketUpgrade(r),
		globalLimits:                globalLimits,
		keyTraffic:                  entry.Traffic,
		modelSpec:                   modelSpec,
		scopeEpoch:                  compiled.scopeEpoch,
		snapshotRevision:            rev,
		snapshotAppliedAt:           compiled.appliedAt,
		now:                         now,
		deferConcurrencyRejectCount: true,
	}
	var release func()
	if s.limiter != nil {
		slots := s.limiter.acquireTrafficSlots(trafficParams)
		if slots.staleRevision {
			return PolicyDecision{}, true, false, nil
		}
		if !slots.allowed {
			hint := resolveQueueHintForDenial(r, slots.errorCode, slots.queueable, slots.queueScope, slots.queueSeq, globalLimits, entry.Traffic)
			return PolicyDecision{
				Allowed:           false,
				StatusCode:        slots.statusCode,
				ErrorCode:         slots.errorCode,
				Message:           slots.message,
				RuleID:            slots.ruleID,
				PolicyRevision:    slots.policyRevision,
				RetryAfterSeconds: slots.retryAfterSeconds,
				RequestedModel:    slots.requestedModel,
				KeyID:             entry.KeyID,
				KeyDigest:         entry.KeyDigest,
				Revision:          snapshotRevision,
			}, false, false, hint
		}
		release = slots.release
	}
	admitted := false
	defer func() {
		if !admitted && release != nil {
			release()
		}
	}()

	// Pre-read unknown-length Tier 1 bodies before charging hard request quotas
	// when Model ACL / canonical model extraction has not already buffered r.Body.
	if ck.hasAnyHardQuota &&
		!modelRes.bodyAlreadyBuffered &&
		bodyLimit > 0 &&
		bodyLimit <= maxChunkedPreReadBytes &&
		r != nil &&
		r.Body != nil &&
		r.Body != http.NoBody &&
		r.ContentLength < 0 &&
		!isTrueWebSocketUpgrade(r) {
		if retryBody != nil && retryBody.captured {
			if int64(len(retryBody.saved)) > bodyLimit {
				s.recordBodyTooLarge()
				return PolicyDecision{
					Allowed:        false,
					StatusCode:     http.StatusRequestEntityTooLarge,
					ErrorCode:      "request_body_too_large",
					Message:        "request body exceeds configured limit",
					RuleID:         bodyRuleID,
					PolicyRevision: bodyPolicyRev,
					KeyID:          entry.KeyID,
					KeyDigest:      entry.KeyDigest,
					Revision:       snapshotRevision,
				}, false, false, nil
			}
		} else {
			origBody := r.Body
			var reservedBytes int64
			reserveDelta := func(delta int64) bool {
				if s.preReadBudget == nil || delta <= 0 {
					return true
				}
				if !s.preReadBudget.tryReserve(entry.KeyID, delta) {
					return false
				}
				reservedBytes += delta
				return true
			}
			releaseReserved := func() {
				if s.preReadBudget != nil && reservedBytes > 0 {
					s.preReadBudget.release(entry.KeyID, reservedBytes)
					reservedBytes = 0
				}
			}
			bodyBytes, err := readBoundedBodyWithBudget(origBody, bodyLimit, -1, reserveDelta)
			_ = origBody.Close()
			if err != nil {
				releaseReserved()
				if errors.Is(err, errPreReadBudgetExceeded) {
					return PolicyDecision{
						Allowed:           false,
						StatusCode:        http.StatusTooManyRequests,
						ErrorCode:         "pre_read_memory_budget_exceeded",
						Message:           "in-flight request body inspection memory budget exceeded",
						RetryAfterSeconds: 1,
						KeyID:             entry.KeyID,
						KeyDigest:         entry.KeyDigest,
						Revision:          snapshotRevision,
					}, false, false, nil
				}
				var maxErr *http.MaxBytesError
				if errors.As(err, &maxErr) {
					s.recordBodyTooLarge()
					return PolicyDecision{
						Allowed:        false,
						StatusCode:     http.StatusRequestEntityTooLarge,
						ErrorCode:      "request_body_too_large",
						Message:        "request body exceeds configured limit",
						RuleID:         bodyRuleID,
						PolicyRevision: bodyPolicyRev,
						KeyID:          entry.KeyID,
						KeyDigest:      entry.KeyDigest,
						Revision:       snapshotRevision,
					}, false, false, nil
				}
				return PolicyDecision{
					Allowed:    false,
					StatusCode: http.StatusBadRequest,
					ErrorCode:  "invalid_request_body",
					Message:    "failed to read request body",
					KeyID:      entry.KeyID,
					KeyDigest:  entry.KeyDigest,
					Revision:   snapshotRevision,
				}, false, false, nil
			}
			if retryBody != nil {
				retryBody.saved = bodyBytes
				retryBody.captured = true
				if reservedBytes > 0 {
					amt := reservedBytes
					reservedBytes = 0
					var releaseOnce sync.Once
					retryBody.setBudgetRelease(func() {
						releaseOnce.Do(func() {
							if s.preReadBudget != nil {
								s.preReadBudget.release(entry.KeyID, amt)
							}
						})
					})
				}
			} else {
				releaseReserved()
			}
			r.Header.Del("Transfer-Encoding")
			r.Header.Del("Content-Length")
			r.TransferEncoding = nil
			if len(bodyBytes) == 0 {
				r.Body = http.NoBody
				r.ContentLength = 0
				r.GetBody = func() (io.ReadCloser, error) { return http.NoBody, nil }
			} else {
				r.Body = io.NopCloser(bytes.NewReader(bodyBytes))
				r.ContentLength = int64(len(bodyBytes))
				r.GetBody = func() (io.ReadCloser, error) {
					return io.NopCloser(bytes.NewReader(bodyBytes)), nil
				}
			}
		}
	}

	// Step 7: Joint Atomic Hard Request Quota + Rate Token Commit (personal + attached shared pools).
	var denied *PolicyDecision
	var staleRev, staleQuota bool
	if ck.hasAnyHardQuota {
		denied, staleRev, staleQuota = s.admitRequestQuota(r, compiled, ck, modelRes.canonicalModel, modelRes.isCatalogList, trafficParams)
	} else {
		denied, staleRev, staleQuota = s.admitZeroHardPlans(compiled, ck, trafficParams)
	}
	if staleRev {
		return PolicyDecision{}, true, staleQuota, nil
	}
	if denied != nil {
		return *denied, false, false, nil
	}

	requestedModel := modelRes.rawModel
	if requestedModel == "" {
		requestedModel = modelRes.canonicalModel
	}

	admitted = true
	return PolicyDecision{
		Allowed:                 true,
		RequestedModel:          requestedModel,
		BodyLimit:               bodyLimit,
		BodyLimitRuleID:         bodyRuleID,
		BodyLimitPolicyRevision: bodyPolicyRev,
		KeyID:                   entry.KeyID,
		KeyDigest:               entry.KeyDigest,
		Revision:                snapshotRevision,
		Release:                 release,
		modelListFilter:         modelRes.listFilter,
	}, false, false, nil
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
	clientIP, proxyUntrustedFallback := ResolveClientIPWithMeta(r, s.trustedProxies)
	return s.rejectInvalidKeyWithContext(
		r,
		s.current.Load(),
		clientIP,
		proxyUntrustedFallback,
		globalLimits,
		scopeEpoch,
		snapshotRevision,
		snapshotAppliedAt,
		now,
		base,
	)
}

func (s *PolicyStore) rejectInvalidKeyWithContext(
	r *http.Request,
	compiled *compiledPolicySnapshot,
	clientIP string,
	proxyUntrustedFallback bool,
	globalLimits GlobalTrafficLimits,
	scopeEpoch uint64,
	snapshotRevision int64,
	snapshotAppliedAt time.Time,
	now time.Time,
	base PolicyDecision,
) (PolicyDecision, bool) {
	if s.limiter != nil &&
		compiled != nil &&
		compiled.globalAccess.anomalyIPBan != nil &&
		compiled.globalAccess.anomalyIPBan.enabled &&
		!proxyUntrustedFallback &&
		!compiled.globalAccess.anomalyIPBan.isExemptIP(clientIP) {
		if banned, retryAfter, ruleID := s.limiter.recordIPFailure(clientIP, scopeEpoch, now); banned {
			s.rejectedTempIPBan.Add(1)
			s.revokeIneligibleConnectionsAndRequests()
			if ruleID == "" {
				ruleID = compiled.globalAccess.anomalyIPBan.ruleID
			}
			return PolicyDecision{
				Allowed:           false,
				StatusCode:        http.StatusTooManyRequests,
				ErrorCode:         "ip_temporarily_banned",
				Message:           "client IP is temporarily banned due to repeated authentication failures",
				RuleID:            ruleID,
				RetryAfterSeconds: retryAfter,
				Revision:          snapshotRevision,
			}, false
		}
	}
	if s.limiter != nil && globalLimits.InvalidKeyRPM > 0 {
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
	compiled *compiledPolicySnapshot,
	clientIP string,
	globalLimits GlobalTrafficLimits,
	keyID string,
	keyDigest string,
	keyTraffic *KeyTrafficLimits,
	scopeEpoch uint64,
	snapshotRevision int64,
	snapshotAppliedAt time.Time,
	now time.Time,
) (PolicyDecision, bool, *evaluateQueueHint) {
	bodyLimit, bodyRuleID, bodyPolicyRev := effectiveBodyLimit(globalLimits.MaxRequestBodyBytes, keyTraffic)
	if bodyLimit > 0 && r != nil && hasNonIdentityContentEncoding(r.Header) {
		return PolicyDecision{
			Allowed:        false,
			StatusCode:     http.StatusUnsupportedMediaType,
			ErrorCode:      "request_content_encoding_unsupported",
			Message:        "compressed request bodies are not supported when request body size limits are active",
			RuleID:         bodyRuleID,
			PolicyRevision: bodyPolicyRev,
			KeyID:          keyID,
			KeyDigest:      keyDigest,
			Revision:       snapshotRevision,
		}, false, nil
	}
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
		}, false, nil
	}

	var rev uint64
	if snapshotRevision > 0 {
		rev = uint64(snapshotRevision)
	}
	trafficParams := jointTrafficParams{
		keyID:                       keyID,
		clientIP:                    clientIP,
		isWebSocket:                 isTrueWebSocketUpgrade(r),
		globalLimits:                globalLimits,
		keyTraffic:                  keyTraffic,
		scopeEpoch:                  scopeEpoch,
		snapshotRevision:            rev,
		snapshotAppliedAt:           snapshotAppliedAt,
		now:                         now,
		deferConcurrencyRejectCount: true,
	}

	var release func()
	if s.limiter != nil {
		slotRes := s.limiter.acquireTrafficSlots(trafficParams)
		if slotRes.staleRevision {
			return PolicyDecision{}, true, nil
		}
		if !slotRes.allowed {
			hint := resolveQueueHintForDenial(r, slotRes.errorCode, slotRes.queueable, slotRes.queueScope, slotRes.queueSeq, globalLimits, keyTraffic)
			return PolicyDecision{
				Allowed:           false,
				StatusCode:        slotRes.statusCode,
				ErrorCode:         slotRes.errorCode,
				Message:           slotRes.message,
				RuleID:            slotRes.ruleID,
				PolicyRevision:    slotRes.policyRevision,
				RetryAfterSeconds: slotRes.retryAfterSeconds,
				RequestedModel:    slotRes.requestedModel,
				KeyID:             keyID,
				KeyDigest:         keyDigest,
				Revision:          snapshotRevision,
			}, false, hint
		}
		release = slotRes.release
	}
	admitted := false
	defer func() {
		if !admitted && release != nil {
			release()
		}
	}()

	if hook := s.testBeforeQuotaLock; hook != nil {
		hook()
	}
	s.quotaTransitionMu.RLock()
	if hook := s.testInsideQuotaRLock; hook != nil {
		hook()
	}
	active := s.current.Load()
	stale := active != compiled ||
		(compiled != nil && (s.quotaStateVersion != compiled.stateVersion ||
			active.stateVersion != compiled.stateVersion ||
			active.snapshot.Revision != compiled.snapshot.Revision ||
			active.snapshot.PublicationVersion != compiled.snapshot.PublicationVersion))
	if stale {
		s.quotaTransitionMu.RUnlock()
		return PolicyDecision{}, true, nil
	}
	if s.hasRollbackFault() {
		s.quotaTransitionMu.RUnlock()
		return s.rollbackFaultDecision(keyID, keyDigest, snapshotRevision, nil), false, nil
	}
	if s.durableState != nil && s.durableState.hasPendingRevisionBarrier() {
		s.quotaTransitionMu.RUnlock()
		return s.pendingRevisionBarrierDecision(keyID, keyDigest, snapshotRevision, nil), false, nil
	}
	if s.limiter != nil {
		committedTok, rateRes := s.limiter.commitRateBuckets(trafficParams)
		if rateRes.staleRevision {
			s.quotaTransitionMu.RUnlock()
			return PolicyDecision{}, true, nil
		}
		if !rateRes.allowed {
			s.quotaTransitionMu.RUnlock()
			return PolicyDecision{
				Allowed:           false,
				StatusCode:        rateRes.statusCode,
				ErrorCode:         rateRes.errorCode,
				Message:           rateRes.message,
				RuleID:            rateRes.ruleID,
				PolicyRevision:    rateRes.policyRevision,
				RetryAfterSeconds: rateRes.retryAfterSeconds,
				RequestedModel:    rateRes.requestedModel,
				KeyID:             keyID,
				KeyDigest:         keyDigest,
				Revision:          snapshotRevision,
			}, false, nil
		}
		if activeAfter := s.current.Load(); activeAfter != compiled || (compiled != nil && s.quotaStateVersion != compiled.stateVersion) {
			s.limiter.refundRateBuckets(committedTok, now)
			s.quotaTransitionMu.RUnlock()
			return PolicyDecision{}, true, nil
		}
	}
	s.quotaTransitionMu.RUnlock()

	admitted = true
	return PolicyDecision{
		Allowed:                 true,
		BodyLimit:               bodyLimit,
		BodyLimitRuleID:         bodyRuleID,
		BodyLimitPolicyRevision: bodyPolicyRev,
		KeyID:                   keyID,
		KeyDigest:               keyDigest,
		Revision:                snapshotRevision,
		Release:                 release,
	}, false, nil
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
	var sawEmpty bool
	record := func(cand string) bool {
		if found == "" {
			found = cand
			return true
		}
		return found == cand
	}

	// 1. Authorization header: matches CPA extractBearerToken semantics, which
	// accepts both "Bearer <token>" (case-insensitive) and raw non-Bearer values.
	for _, raw := range r.Header.Values("Authorization") {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			sawEmpty = true
			continue
		}
		parts := strings.SplitN(trimmed, " ", 2)
		if len(parts) == 2 && strings.EqualFold(parts[0], "bearer") {
			tok := strings.TrimSpace(parts[1])
			if tok == "" {
				sawEmpty = true
				continue
			}
			if !record(tok) {
				return "", true
			}
			continue
		}
		if len(parts) == 1 && strings.EqualFold(parts[0], "bearer") && strings.Contains(raw, " ") {
			sawEmpty = true
			continue
		}
		if !record(trimmed) {
			return "", true
		}
	}

	// 2. X-Api-Key and X-Goog-Api-Key headers (CPA reads raw .Get without trim).
	for _, hdr := range []string{"X-Api-Key", "X-Goog-Api-Key"} {
		for _, raw := range r.Header.Values(hdr) {
			trimmed := strings.TrimSpace(raw)
			if trimmed == "" {
				sawEmpty = true
				continue
			}
			if trimmed != raw {
				return "", true
			}
			if !record(raw) {
				return "", true
			}
		}
	}

	// 3. Query parameters: CPA checks both ?key= and ?auth_token=.
	if r.URL != nil && r.URL.RawQuery != "" {
		q, parseErr := url.ParseQuery(r.URL.RawQuery)
		if parseErr != nil {
			// Fail closed as ambiguous if malformed query syntax (e.g. semicolon
			// separator or invalid escape) touches credential parameter names.
			if rawQueryMentionsCredentialParam(r.URL.RawQuery) {
				return "", true
			}
		}
		for _, param := range []string{"key", "auth_token"} {
			for _, raw := range q[param] {
				trimmed := strings.TrimSpace(raw)
				if trimmed == "" {
					sawEmpty = true
					continue
				}
				if trimmed != raw {
					return "", true
				}
				if !record(raw) {
					return "", true
				}
			}
		}
	}

	if found != "" && sawEmpty {
		return "", true
	}
	return found, false
}

func rawQueryMentionsCredentialParam(rawQuery string) bool {
	for _, seg := range strings.FieldsFunc(rawQuery, func(r rune) bool { return r == '&' || r == ';' }) {
		k := seg
		if idx := strings.IndexByte(seg, '='); idx >= 0 {
			k = seg[:idx]
		}
		if k == "key" || k == "auth_token" {
			return true
		}
		if dec, err := url.QueryUnescape(k); err == nil && (dec == "key" || dec == "auth_token") {
			return true
		}
	}
	return false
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

func needsModelExtractionAt(ck *compiledKeyEntry, nowMs int64) bool {
	if ck == nil {
		return false
	}
	return ck.needsStaticModelExtraction || hasActiveModelScopedSoftHoldAt(ck, nowMs)
}

func isCompiledKeyWebSocketEligibleAt(ck *compiledKeyEntry, nowMs int64) bool {
	if ck == nil {
		return false
	}
	return isEntryActiveAt(ck.entry, nowMs) &&
		!ck.hasAnyHardQuota &&
		ck.modelAccess == nil &&
		!needsModelExtractionAt(ck, nowMs) &&
		!hasActiveSoftHoldAt(ck, nowMs)
}

func collectRevokedDigests(prev, next *compiledPolicySnapshot, nowMs int64) []string {
	var revoked []string
	seen := make(map[string]struct{})
	for digest, ck := range next.byDigest {
		if !isCompiledKeyWebSocketEligibleAt(ck, nowMs) {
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
	PoolID         string `json:"poolId,omitempty"`
	RuleID         string `json:"ruleId,omitempty"`
	PolicyRevision int64  `json:"policyRevision,omitempty"`
	Durability     string `json:"durability,omitempty"`
	Limit          *int64 `json:"limit,omitempty"`
	Used           *int64 `json:"used,omitempty"`
	WindowStartMs  int64  `json:"windowStartMs,omitempty"`
	WindowEndMs    int64  `json:"windowEndMs,omitempty"`
	RequestedModel string `json:"requestedModel,omitempty"`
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
	setNoIndexHeader(w)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(policyErrorEnvelope{
		Error: policyErrorBody{
			Code:           decision.ErrorCode,
			Message:        decision.Message,
			PoolID:         decision.PoolID,
			RuleID:         decision.RuleID,
			PolicyRevision: decision.PolicyRevision,
			Durability:     decision.Durability,
			Limit:          decision.QuotaLimit,
			Used:           decision.QuotaUsed,
			WindowStartMs:  decision.WindowStartMs,
			WindowEndMs:    decision.WindowEndMs,
			RequestedModel: decision.RequestedModel,
		},
	})
}

func clonePolicySnapshotDurableRetain(src *PolicySnapshotDurableRetain) *PolicySnapshotDurableRetain {
	if src == nil {
		return nil
	}
	return &PolicySnapshotDurableRetain{
		LiveKeyIDs:         slices.Clone(src.LiveKeyIDs),
		LivePolicyRuleKeys: slices.Clone(src.LivePolicyRuleKeys),
		LivePoolRuleKeys:   slices.Clone(src.LivePoolRuleKeys),
	}
}

func validateAndCompileDurableRetain(raw *PolicySnapshotDurableRetain) (*PolicySnapshotDurableRetain, *durableRetainIndex, error) {
	if raw == nil {
		return nil, nil, nil
	}
	normKeyIDs := make([]string, 0, len(raw.LiveKeyIDs))
	liveKeySet := make(map[string]struct{}, len(raw.LiveKeyIDs))
	for i, id := range raw.LiveKeyIDs {
		trimmed := strings.TrimSpace(id)
		if !isValidPolicyIDField(trimmed) {
			return nil, nil, fmt.Errorf("policy snapshot durableRetain.liveKeyIds[%d] is invalid", i)
		}
		if _, dup := liveKeySet[trimmed]; dup {
			continue
		}
		liveKeySet[trimmed] = struct{}{}
		normKeyIDs = append(normKeyIDs, trimmed)
	}
	slices.Sort(normKeyIDs)

	normPolicyRules := make([]string, 0, len(raw.LivePolicyRuleKeys))
	livePolicyRuleSet := make(map[string]struct{}, len(raw.LivePolicyRuleKeys))
	for i, rk := range raw.LivePolicyRuleKeys {
		trimmed := strings.TrimSpace(rk)
		left, right, ok := strings.Cut(trimmed, ":")
		if !ok || !isValidPolicyIDField(left) || !isValidPolicyIDField(right) {
			return nil, nil, fmt.Errorf("policy snapshot durableRetain.livePolicyRuleKeys[%d] %q is invalid", i, rk)
		}
		if _, dup := livePolicyRuleSet[trimmed]; dup {
			continue
		}
		livePolicyRuleSet[trimmed] = struct{}{}
		normPolicyRules = append(normPolicyRules, trimmed)
	}
	slices.Sort(normPolicyRules)

	normPoolRules := make([]string, 0, len(raw.LivePoolRuleKeys))
	livePoolRuleSet := make(map[string]struct{}, len(raw.LivePoolRuleKeys))
	for i, rk := range raw.LivePoolRuleKeys {
		trimmed := strings.TrimSpace(rk)
		left, right, ok := strings.Cut(trimmed, ":")
		if !ok || !isValidPolicyIDField(left) || !isValidPolicyIDField(right) {
			return nil, nil, fmt.Errorf("policy snapshot durableRetain.livePoolRuleKeys[%d] %q is invalid", i, rk)
		}
		if _, dup := livePoolRuleSet[trimmed]; dup {
			continue
		}
		livePoolRuleSet[trimmed] = struct{}{}
		normPoolRules = append(normPoolRules, trimmed)
	}
	slices.Sort(normPoolRules)

	norm := &PolicySnapshotDurableRetain{
		LiveKeyIDs:         normKeyIDs,
		LivePolicyRuleKeys: normPolicyRules,
		LivePoolRuleKeys:   normPoolRules,
	}
	idx := &durableRetainIndex{
		liveKeyIDs:         liveKeySet,
		livePolicyRuleKeys: livePolicyRuleSet,
		livePoolRuleKeys:   livePoolRuleSet,
	}
	return norm, idx, nil
}

func policySnapshotDurableRetainEqual(a, b *PolicySnapshotDurableRetain) bool {
	if a == nil || b == nil {
		return a == b
	}
	return slices.Equal(a.LiveKeyIDs, b.LiveKeyIDs) &&
		slices.Equal(a.LivePolicyRuleKeys, b.LivePolicyRuleKeys) &&
		slices.Equal(a.LivePoolRuleKeys, b.LivePoolRuleKeys)
}

func globalAccessSpecsEqual(a, b *GlobalAccessLimits) bool {
	if a == nil || b == nil {
		return a == b
	}
	if (a.IPAccess == nil) != (b.IPAccess == nil) {
		return false
	}
	if a.IPAccess != nil {
		if a.IPAccess.RuleID != b.IPAccess.RuleID ||
			a.IPAccess.Mode != b.IPAccess.Mode ||
			!slices.Equal(a.IPAccess.CIDRs, b.IPAccess.CIDRs) {
			return false
		}
	}
	if (a.EndpointAccess == nil) != (b.EndpointAccess == nil) {
		return false
	}
	if a.EndpointAccess != nil {
		if a.EndpointAccess.RuleID != b.EndpointAccess.RuleID ||
			a.EndpointAccess.Mode != b.EndpointAccess.Mode ||
			a.EndpointAccess.DenyUngovernedSpecialPaths != b.EndpointAccess.DenyUngovernedSpecialPaths ||
			!slices.Equal(a.EndpointAccess.Protocols, b.EndpointAccess.Protocols) ||
			!slices.Equal(a.EndpointAccess.Endpoints, b.EndpointAccess.Endpoints) {
			return false
		}
	}
	if !scheduleAccessSpecsEqual(a.ScheduleAccess, b.ScheduleAccess) {
		return false
	}
	if !anomalyIPBanSpecsEqual(a.AnomalyIPBan, b.AnomalyIPBan) {
		return false
	}
	return true
}

func compiledSoftQuotaHoldsEqual(a, b []compiledSoftQuotaHold) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].spec != b[i].spec {
			return false
		}
	}
	return true
}

func compiledQuotaRulesEqual(a, b []compiledQuotaRule) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].rule != b[i].rule || a[i].windowHash != b[i].windowHash {
			return false
		}
	}
	return true
}

func compiledKeySoftQuotaEqual(a, b *compiledKeySoftQuota) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.policyID == b.policyID &&
		a.policyRevision == b.policyRevision &&
		compiledSoftQuotaHoldsEqual(a.holds, b.holds)
}

func compiledKeyRequestQuotaEqual(a, b *compiledRequestQuota) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.policyID == b.policyID &&
		a.policyRevision == b.policyRevision &&
		compiledQuotaRulesEqual(a.rules, b.rules)
}

func keyIPAccessSpecsEqual(a, b *KeyIPAccessSpec) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.PolicyID == b.PolicyID &&
		a.PolicyRevision == b.PolicyRevision &&
		a.RuleID == b.RuleID &&
		a.Mode == b.Mode &&
		slices.Equal(a.CIDRs, b.CIDRs)
}

func keyEndpointAccessSpecsEqual(a, b *KeyEndpointAccessSpec) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.PolicyID == b.PolicyID &&
		a.PolicyRevision == b.PolicyRevision &&
		a.RuleID == b.RuleID &&
		a.Mode == b.Mode &&
		a.DenyUngovernedSpecialPaths == b.DenyUngovernedSpecialPaths &&
		slices.Equal(a.Protocols, b.Protocols) &&
		slices.Equal(a.Endpoints, b.Endpoints)
}

func keyModelAccessSpecsEqual(a, b *KeyModelAccessSpec) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.PolicyID == b.PolicyID &&
		a.PolicyRevision == b.PolicyRevision &&
		a.RuleID == b.RuleID &&
		a.Mode == b.Mode &&
		a.DenyReservedPrefixes == b.DenyReservedPrefixes &&
		slices.Equal(a.Models, b.Models)
}

func keyTrafficLimitsEqual(a, b *KeyTrafficLimits) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.PolicyID == b.PolicyID &&
		a.PolicyRevision == b.PolicyRevision &&
		a.RPM == b.RPM &&
		a.Burst == b.Burst &&
		a.RPS == b.RPS &&
		a.RPSBurst == b.RPSBurst &&
		a.MaxConcurrent == b.MaxConcurrent &&
		a.MaxWSConnections == b.MaxWSConnections &&
		a.MaxRequestBodyBytes == b.MaxRequestBodyBytes &&
		a.RPMRuleID == b.RPMRuleID &&
		a.RPSRuleID == b.RPSRuleID &&
		a.ConcurrencyRuleID == b.ConcurrencyRuleID &&
		a.WSConnectionsRuleID == b.WSConnectionsRuleID &&
		a.BodySizeRuleID == b.BodySizeRuleID &&
		a.QueueMaxDepth == b.QueueMaxDepth &&
		a.QueueTimeoutMs == b.QueueTimeoutMs &&
		slices.Equal(a.ModelLimits, b.ModelLimits)
}

func hasAuthoritativePolicyPayloadChanged(
	prev *compiledPolicySnapshot,
	snap PolicySnapshot,
	globalLimits GlobalTrafficLimits,
	poolsByID map[string]compiledSharedPool,
	byDigest map[string]*compiledKeyEntry,
) bool {
	if prev == nil {
		return true
	}
	if prev.snapshot.SchemaVersion != snap.SchemaVersion {
		return true
	}
	if (prev.snapshot.UsageWatermark == nil) != (snap.UsageWatermark == nil) {
		return true
	}
	if prev.snapshot.UsageWatermark != nil && *prev.snapshot.UsageWatermark != *snap.UsageWatermark {
		return true
	}
	if !policySnapshotDurableRetainEqual(prev.snapshot.DurableRetain, snap.DurableRetain) {
		return true
	}
	if prev.globalLimits != globalLimits {
		return true
	}
	if (prev.snapshot.GlobalTraffic == nil) != (snap.GlobalTraffic == nil) {
		return true
	}
	if prev.snapshot.GlobalTraffic != nil && *prev.snapshot.GlobalTraffic != *snap.GlobalTraffic {
		return true
	}
	if !globalAccessSpecsEqual(prev.snapshot.GlobalAccess, snap.GlobalAccess) {
		return true
	}
	if len(prev.poolsByID) != len(poolsByID) {
		return true
	}
	for pid, np := range poolsByID {
		pp, ok := prev.poolsByID[pid]
		if !ok || pp.poolRevision != np.poolRevision {
			return true
		}
		if !compiledSoftQuotaHoldsEqual(pp.softQuota, np.softQuota) ||
			!compiledQuotaRulesEqual(pp.requestQuota, np.requestQuota) {
			return true
		}
	}
	if len(prev.byDigest) != len(byDigest) {
		return true
	}
	for digest, nk := range byDigest {
		pk, ok := prev.byDigest[digest]
		if !ok {
			return true
		}
		if pk.entry.KeyID != nk.entry.KeyID ||
			pk.entry.Lifecycle != nk.entry.Lifecycle ||
			pk.entry.ExpiresAtMs != nk.entry.ExpiresAtMs ||
			!slices.Equal(pk.entry.PoolIDs, nk.entry.PoolIDs) {
			return true
		}
		if !compiledKeySoftQuotaEqual(pk.softQuota, nk.softQuota) ||
			!compiledKeyRequestQuotaEqual(pk.requestQuota, nk.requestQuota) ||
			!keyIPAccessSpecsEqual(pk.entry.IPAccess, nk.entry.IPAccess) ||
			!keyEndpointAccessSpecsEqual(pk.entry.EndpointAccess, nk.entry.EndpointAccess) ||
			!keyScheduleAccessSpecsEqual(pk.entry.ScheduleAccess, nk.entry.ScheduleAccess) ||
			!keyModelAccessSpecsEqual(pk.entry.ModelAccess, nk.entry.ModelAccess) ||
			!keyTrafficLimitsEqual(pk.entry.Traffic, nk.entry.Traffic) {
			return true
		}
	}
	return false
}

func hasDynamicPolicyStateChanged(
	prev *compiledPolicySnapshot,
	snap PolicySnapshot,
	globalLimits GlobalTrafficLimits,
	poolsByID map[string]compiledSharedPool,
	byDigest map[string]*compiledKeyEntry,
) bool {
	if prev == nil || prev.snapshot.PublicationVersion != snap.PublicationVersion {
		return true
	}
	return hasAuthoritativePolicyPayloadChanged(prev, snap, globalLimits, poolsByID, byDigest)
}
