package ingress

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// MaxRequestBodyBytesLimit is the hard upper bound (512 MiB) accepted for
	// configured request body size limits in snapshots or environment defaults.
	MaxRequestBodyBytesLimit int64 = 512 << 20

	// maxChunkedPreReadBytes is the bounded pre-read ceiling (4 MiB) separating
	// the two-tier request body size limit contract:
	//   - Tier 1 (strict pre-admission): requests with known Content-Length > limit
	//     (any limit) or unknown-length/chunked requests with limit <= 4 MiB are
	//     rejected with deterministic 413 request_body_too_large before dialing
	//     upstream (0 upstream bytes).
	//   - Tier 2 (streaming amplification guard): unknown-length/chunked requests
	//     with limit > 4 MiB stream through http.MaxBytesReader without buffering
	//     > 4 MiB in memory, guaranteeing upstream never receives > limit bytes
	//     and returning 413 whenever the cap is exceeded before upstream response
	//     headers are accepted/committed by ReverseProxy. Prefix bytes <= limit
	//     may reach upstream, and an early upstream response whose headers are
	//     committed before limit is crossed is forwarded as-is (overflow after
	//     response headers are committed cannot retroactively produce 413).
	maxChunkedPreReadBytes int64 = 4 << 20

	trafficLimiterShards   = 64
	maxTrackedKeysPerShard = 1024
	maxInvalidKeyIPBuckets = 4096

	trafficSweepMinInterval = 30 * time.Second
)

// GlobalTrafficLimits defines global ingress traffic limits applied across
// governed gateway requests.
type GlobalTrafficLimits struct {
	MaxConcurrentRequests int   `json:"maxConcurrentRequests,omitempty"`
	MaxRequestBodyBytes   int64 `json:"maxRequestBodyBytes,omitempty"`
	InvalidKeyRPM         int   `json:"invalidKeyRpm,omitempty"`
	InvalidKeyBurst       int   `json:"invalidKeyBurst,omitempty"`
}

// IsZero reports whether all global traffic limits are unset (zero).
func (g GlobalTrafficLimits) IsZero() bool {
	return g.MaxConcurrentRequests == 0 &&
		g.MaxRequestBodyBytes == 0 &&
		g.InvalidKeyRPM == 0 &&
		g.InvalidKeyBurst == 0
}

// ValidateGlobalTrafficLimits validates a GlobalTrafficLimits configuration.
func ValidateGlobalTrafficLimits(g GlobalTrafficLimits) error {
	if g.MaxConcurrentRequests < 0 {
		return fmt.Errorf("globalTraffic.maxConcurrentRequests must not be negative (%d)", g.MaxConcurrentRequests)
	}
	if g.MaxRequestBodyBytes < 0 {
		return fmt.Errorf("globalTraffic.maxRequestBodyBytes must not be negative (%d)", g.MaxRequestBodyBytes)
	}
	if g.MaxRequestBodyBytes > MaxRequestBodyBytesLimit {
		return fmt.Errorf("globalTraffic.maxRequestBodyBytes %d exceeds maximum %d", g.MaxRequestBodyBytes, MaxRequestBodyBytesLimit)
	}
	if g.InvalidKeyRPM < 0 {
		return fmt.Errorf("globalTraffic.invalidKeyRpm must not be negative (%d)", g.InvalidKeyRPM)
	}
	if g.InvalidKeyBurst < 0 {
		return fmt.Errorf("globalTraffic.invalidKeyBurst must not be negative (%d)", g.InvalidKeyBurst)
	}
	if g.InvalidKeyBurst > 0 && g.InvalidKeyRPM <= 0 {
		return fmt.Errorf("globalTraffic.invalidKeyBurst (%d) requires globalTraffic.invalidKeyRpm > 0", g.InvalidKeyBurst)
	}
	return nil
}

// KeyTrafficLimits defines per-key traffic limits bound to a canonical API key.
type KeyTrafficLimits struct {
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

// IsZero reports whether all per-key traffic limit fields are empty/zero.
func (k KeyTrafficLimits) IsZero() bool {
	return k.PolicyID == "" &&
		k.PolicyRevision == 0 &&
		k.RPM == 0 &&
		k.Burst == 0 &&
		k.MaxConcurrent == 0 &&
		k.MaxRequestBodyBytes == 0 &&
		k.RPMRuleID == "" &&
		k.ConcurrencyRuleID == "" &&
		k.BodySizeRuleID == ""
}

func validateKeyTrafficLimits(keyID string, k KeyTrafficLimits) error {
	if k.PolicyRevision < 0 {
		return fmt.Errorf("policy snapshot key %q has negative traffic.policyRevision %d", keyID, k.PolicyRevision)
	}
	if k.RPM < 0 {
		return fmt.Errorf("policy snapshot key %q has negative traffic.rpm %d", keyID, k.RPM)
	}
	if k.Burst < 0 {
		return fmt.Errorf("policy snapshot key %q has negative traffic.burst %d", keyID, k.Burst)
	}
	if k.Burst > 0 && k.RPM <= 0 {
		return fmt.Errorf("policy snapshot key %q has traffic.burst %d without traffic.rpm > 0", keyID, k.Burst)
	}
	if k.MaxConcurrent < 0 {
		return fmt.Errorf("policy snapshot key %q has negative traffic.maxConcurrent %d", keyID, k.MaxConcurrent)
	}
	if k.MaxRequestBodyBytes < 0 {
		return fmt.Errorf("policy snapshot key %q has negative traffic.maxRequestBodyBytes %d", keyID, k.MaxRequestBodyBytes)
	}
	if k.MaxRequestBodyBytes > MaxRequestBodyBytesLimit {
		return fmt.Errorf("policy snapshot key %q traffic.maxRequestBodyBytes %d exceeds maximum %d", keyID, k.MaxRequestBodyBytes, MaxRequestBodyBytesLimit)
	}
	return nil
}

func sanitizeGlobalTrafficLimits(g GlobalTrafficLimits) GlobalTrafficLimits {
	if g.MaxConcurrentRequests < 0 {
		g.MaxConcurrentRequests = 0
	}
	if g.MaxRequestBodyBytes < 0 {
		g.MaxRequestBodyBytes = 0
	} else if g.MaxRequestBodyBytes > MaxRequestBodyBytesLimit {
		g.MaxRequestBodyBytes = MaxRequestBodyBytesLimit
	}
	if g.InvalidKeyRPM < 0 {
		g.InvalidKeyRPM = 0
	}
	if g.InvalidKeyBurst < 0 || g.InvalidKeyRPM <= 0 {
		g.InvalidKeyBurst = 0
	}
	return g
}

func effectiveBurst(rpm, burst int) int {
	if burst > 0 {
		return burst
	}
	if rpm > 1 {
		return rpm
	}
	return 1
}

func minPositiveInt(a, b int) int {
	switch {
	case a > 0 && b > 0:
		if a < b {
			return a
		}
		return b
	case a > 0:
		return a
	case b > 0:
		return b
	default:
		return 0
	}
}

func minPositiveInt64(a, b int64) int64 {
	switch {
	case a > 0 && b > 0:
		if a < b {
			return a
		}
		return b
	case a > 0:
		return a
	case b > 0:
		return b
	default:
		return 0
	}
}

// mergeGlobalTrafficLimits combines environment/config defaults with snapshot
// global limits by selecting the stricter positive limit for each field.
func mergeGlobalTrafficLimits(def GlobalTrafficLimits, snap *GlobalTrafficLimits) GlobalTrafficLimits {
	if snap == nil {
		return def
	}
	merged := GlobalTrafficLimits{
		MaxConcurrentRequests: minPositiveInt(def.MaxConcurrentRequests, snap.MaxConcurrentRequests),
		MaxRequestBodyBytes:   minPositiveInt64(def.MaxRequestBodyBytes, snap.MaxRequestBodyBytes),
	}
	switch {
	case def.InvalidKeyRPM > 0 && snap.InvalidKeyRPM > 0:
		merged.InvalidKeyRPM = min(def.InvalidKeyRPM, snap.InvalidKeyRPM)
		defBurst := effectiveBurst(def.InvalidKeyRPM, def.InvalidKeyBurst)
		snapBurst := effectiveBurst(snap.InvalidKeyRPM, snap.InvalidKeyBurst)
		merged.InvalidKeyBurst = min(defBurst, snapBurst)
	case def.InvalidKeyRPM > 0:
		merged.InvalidKeyRPM = def.InvalidKeyRPM
		merged.InvalidKeyBurst = def.InvalidKeyBurst
	case snap.InvalidKeyRPM > 0:
		merged.InvalidKeyRPM = snap.InvalidKeyRPM
		merged.InvalidKeyBurst = snap.InvalidKeyBurst
	}
	return merged
}

func effectiveBodyLimit(globalMax int64, keyTraffic *KeyTrafficLimits) (limit int64, ruleID string, policyRevision int64) {
	var keyMax int64
	if keyTraffic != nil {
		keyMax = keyTraffic.MaxRequestBodyBytes
	}
	switch {
	case globalMax > 0 && keyMax > 0:
		if keyMax <= globalMax {
			return keyMax, keyTraffic.BodySizeRuleID, keyTraffic.PolicyRevision
		}
		return globalMax, "", 0
	case keyMax > 0:
		return keyMax, keyTraffic.BodySizeRuleID, keyTraffic.PolicyRevision
	case globalMax > 0:
		return globalMax, "", 0
	default:
		return 0, "", 0
	}
}

// ParseTrustedProxies parses a list of IP addresses or CIDR ranges into canonical
// netip.Prefix entries. IPv4-mapped IPv6 addresses and prefixes are unmapped to IPv4.
func ParseTrustedProxies(cidrsOrIPs []string) ([]netip.Prefix, error) {
	if len(cidrsOrIPs) == 0 {
		return nil, nil
	}
	prefixes := make([]netip.Prefix, 0, len(cidrsOrIPs))
	for _, raw := range cidrsOrIPs {
		p, err := parseTrustedProxyEntry(raw)
		if err != nil {
			return nil, err
		}
		prefixes = append(prefixes, p)
	}
	return prefixes, nil
}

func parseTrustedProxyEntry(raw string) (netip.Prefix, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return netip.Prefix{}, errors.New("trusted proxy entry must not be empty")
	}
	if strings.Contains(trimmed, "/") {
		p, err := netip.ParsePrefix(trimmed)
		if err != nil {
			return netip.Prefix{}, fmt.Errorf("invalid trusted proxy CIDR %q: %w", trimmed, err)
		}
		if p.Addr().Zone() != "" {
			return netip.Prefix{}, fmt.Errorf("invalid trusted proxy CIDR %q: zone not allowed", trimmed)
		}
		if p.Addr().Is4In6() && p.Bits() >= 96 {
			p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
		}
		return p.Masked(), nil
	}
	addr, err := netip.ParseAddr(trimmed)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("invalid trusted proxy IP %q: %w", trimmed, err)
	}
	if addr.Zone() != "" {
		return netip.Prefix{}, fmt.Errorf("invalid trusted proxy IP %q: zone not allowed", trimmed)
	}
	addr = addr.Unmap()
	return netip.PrefixFrom(addr, addr.BitLen()), nil
}

func parseRequestIP(raw string) (netip.Addr, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return netip.Addr{}, false
	}
	if ap, err := netip.ParseAddrPort(trimmed); err == nil {
		return ap.Addr().WithZone("").Unmap(), true
	}
	if host, _, err := net.SplitHostPort(trimmed); err == nil {
		if addr, err := netip.ParseAddr(strings.TrimSpace(host)); err == nil {
			return addr.WithZone("").Unmap(), true
		}
	}
	unbracketed := trimmed
	if strings.HasPrefix(unbracketed, "[") && strings.HasSuffix(unbracketed, "]") {
		unbracketed = unbracketed[1 : len(unbracketed)-1]
	}
	if addr, err := netip.ParseAddr(unbracketed); err == nil {
		return addr.WithZone("").Unmap(), true
	}
	return netip.Addr{}, false
}

func isTrustedProxyIP(addr netip.Addr, trusted []netip.Prefix) bool {
	if !addr.IsValid() || len(trusted) == 0 {
		return false
	}
	addr = addr.Unmap()
	for _, prefix := range trusted {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// ResolveClientIP determines the effective client IP for rate-limiting purposes.
// By default (when trustedProxies is empty or r.RemoteAddr does not match any
// trusted proxy), it always returns the normalized IP from r.RemoteAddr and
// ignores X-Forwarded-For and X-Real-IP headers. When r.RemoteAddr matches a
// trusted proxy, it scans X-Forwarded-For from right to left, skipping trusted
// proxies and returning the first untrusted valid client IP.
func ResolveClientIP(r *http.Request, trustedProxies []netip.Prefix) string {
	if r == nil {
		return ""
	}
	remoteAddr, ok := parseRequestIP(r.RemoteAddr)
	if !ok {
		return strings.TrimSpace(r.RemoteAddr)
	}
	if len(trustedProxies) == 0 || !isTrustedProxyIP(remoteAddr, trustedProxies) {
		return remoteAddr.String()
	}

	xffHeaders := r.Header.Values("X-Forwarded-For")
	if len(xffHeaders) > 0 {
		var lastValid netip.Addr
		stopped := false
		for hi := len(xffHeaders) - 1; hi >= 0 && !stopped; hi-- {
			rem := xffHeaders[hi]
			for {
				idx := strings.LastIndexByte(rem, ',')
				var part string
				if idx >= 0 {
					part = strings.TrimSpace(rem[idx+1:])
				} else {
					part = strings.TrimSpace(rem)
				}
				if part == "" {
					// Empty entry inside X-Forwarded-For terminates leftward trust traversal.
					stopped = true
					break
				}
				hopIP, valid := parseRequestIP(part)
				if !valid {
					// Fail closed on malformed hop; do not trust entries further left.
					stopped = true
					break
				}
				lastValid = hopIP
				if !isTrustedProxyIP(hopIP, trustedProxies) {
					return hopIP.String()
				}
				if idx < 0 {
					break
				}
				rem = rem[:idx]
			}
		}
		if lastValid.IsValid() {
			return lastValid.String()
		}
		return remoteAddr.String()
	}

	realIPHeaders := r.Header.Values("X-Real-IP")
	if len(realIPHeaders) == 1 {
		if realIP, valid := parseRequestIP(realIPHeaders[0]); valid {
			return realIP.String()
		}
	}
	return remoteAddr.String()
}

type tokenBucketState struct {
	tokens          float64
	lastRefill      time.Time
	rpm             int
	capacity        float64
	appliedRevision uint64
}

func (b *tokenBucketState) init(rpm, burst int, revision uint64, now time.Time) {
	capVal := float64(effectiveBurst(rpm, burst))
	b.tokens = capVal
	b.lastRefill = now
	b.rpm = rpm
	b.capacity = capVal
	b.appliedRevision = revision
}

// settleTo accrues tokens up to at using the bucket's active (rpm, capacity).
// It never moves lastRefill backwards when !at.After(b.lastRefill).
func (b *tokenBucketState) settleTo(at time.Time) {
	if b.rpm > 0 && b.capacity > 0 && at.After(b.lastRefill) {
		b.tokens += at.Sub(b.lastRefill).Seconds() * (float64(b.rpm) / 60.0)
		if b.tokens > b.capacity {
			b.tokens = b.capacity
		}
		if b.tokens < 0 {
			b.tokens = 0
		}
		b.lastRefill = at
	}
}

// transitionTo migrates the bucket to (rpm, burst) at effectiveAt, settling any
// prior elapsed time using the old (rpm, capacity) while enforcing monotonic
// snapshot revisions and monotonic lastRefill timestamps.
func (b *tokenBucketState) transitionTo(rpm, burst int, revision uint64, effectiveAt time.Time) {
	if revision > 0 && revision < b.appliedRevision {
		return
	}
	newCap := float64(effectiveBurst(rpm, burst))
	if b.rpm == rpm && b.capacity == newCap {
		if revision > b.appliedRevision {
			b.appliedRevision = revision
		}
		return
	}

	b.settleTo(effectiveAt)
	if effectiveAt.After(b.lastRefill) {
		b.lastRefill = effectiveAt
	}
	b.rpm = rpm
	b.capacity = newCap
	if revision > b.appliedRevision {
		b.appliedRevision = revision
	}
	if b.tokens > b.capacity {
		b.tokens = b.capacity
	}
	if b.tokens < 0 {
		b.tokens = 0
	}
}

// refill updates token balance smoothly using the supplied clock and config,
// settling prior elapsed time under the old rate and preserving monotonic lastRefill.
func (b *tokenBucketState) refill(rpm, burst int, now time.Time) {
	b.transitionTo(rpm, burst, 0, now)
	b.settleTo(now)
}

func (b *tokenBucketState) isFullAt(now time.Time) bool {
	if b.rpm <= 0 || b.capacity <= 0 {
		return true
	}
	if b.tokens >= b.capacity {
		return true
	}
	elapsed := now.Sub(b.lastRefill)
	if elapsed <= 0 {
		return false
	}
	projected := b.tokens + elapsed.Seconds()*(float64(b.rpm)/60.0)
	return projected >= b.capacity
}

func retryAfterSeconds(deficit float64, rpm int) int {
	if rpm <= 0 || deficit <= 0 {
		return 1
	}
	waitSec := deficit * 60.0 / float64(rpm)
	if waitSec > 1e-9 {
		waitSec -= 1e-9
	}
	secs := int(math.Ceil(waitSec))
	if secs < 1 {
		return 1
	}
	return secs
}

type keyTrafficState struct {
	inFlight atomic.Int64
	hasRPM   bool
	bucket   tokenBucketState
	lastUsed time.Time
}

type keyTrafficShard struct {
	mu              sync.Mutex
	entries         map[string]*keyTrafficState
	scopeEpoch      uint64
	appliedRevision uint64
	_               [32]byte // cache-line padding to minimize false sharing across shards
}

type invalidIPBucket struct {
	ip       string
	bucket   tokenBucketState
	lastUsed time.Time
	prev     *invalidIPBucket
	next     *invalidIPBucket
}

type invalidKeyLimiter struct {
	mu              sync.Mutex
	buckets         map[string]*invalidIPBucket
	head            *invalidIPBucket // most recently used
	tail            *invalidIPBucket // least recently used
	maxSize         int
	tracked         *atomic.Int64
	scopeEpoch      uint64
	appliedRevision uint64
}

func newInvalidKeyLimiter(maxSize int, tracked *atomic.Int64) *invalidKeyLimiter {
	if maxSize <= 0 {
		maxSize = maxInvalidKeyIPBuckets
	}
	return &invalidKeyLimiter{
		buckets: make(map[string]*invalidIPBucket),
		maxSize: maxSize,
		tracked: tracked,
	}
}

func (l *invalidKeyLimiter) moveToFrontLocked(node *invalidIPBucket) {
	if node == l.head {
		return
	}
	l.unlinkLocked(node)
	l.pushFrontLocked(node)
}

func (l *invalidKeyLimiter) pushFrontLocked(node *invalidIPBucket) {
	node.prev = nil
	node.next = l.head
	if l.head != nil {
		l.head.prev = node
	} else {
		l.tail = node
	}
	l.head = node
}

func (l *invalidKeyLimiter) unlinkLocked(node *invalidIPBucket) {
	if node.prev != nil {
		node.prev.next = node.next
	} else {
		l.head = node.next
	}
	if node.next != nil {
		node.next.prev = node.prev
	} else {
		l.tail = node.prev
	}
	node.prev = nil
	node.next = nil
}

func (l *invalidKeyLimiter) removeLocked(node *invalidIPBucket) {
	l.unlinkLocked(node)
	delete(l.buckets, node.ip)
	if l.tracked != nil {
		l.tracked.Store(int64(len(l.buckets)))
	}
}

// evictExpiredFromTailLocked removes fully refilled buckets starting from the
// LRU tail, bounded by limit (0 means unbounded).
func (l *invalidKeyLimiter) evictExpiredFromTailLocked(now time.Time, limit int) {
	checked := 0
	for cur := l.tail; cur != nil && (limit <= 0 || checked < limit); {
		prev := cur.prev
		checked++
		if cur.bucket.isFullAt(now) {
			l.removeLocked(cur)
		}
		cur = prev
	}
}

// reconcileConfig synchronizes invalidKeyLimiter with scope changes and snapshot
// invalid-key RPM/burst transitions at effectiveAt.
func (l *invalidKeyLimiter) reconcileConfig(scopeEpoch uint64, rpm, burst int, revision uint64, effectiveAt time.Time) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	if scopeEpoch > 0 && l.scopeEpoch != scopeEpoch {
		l.buckets = make(map[string]*invalidIPBucket)
		l.head = nil
		l.tail = nil
		if l.tracked != nil {
			l.tracked.Store(0)
		}
		l.scopeEpoch = scopeEpoch
		l.appliedRevision = 0
	}
	if revision > l.appliedRevision {
		l.appliedRevision = revision
	}
	if revision > 0 {
		if rpm > 0 {
			for _, node := range l.buckets {
				node.bucket.transitionTo(rpm, burst, revision, effectiveAt)
			}
		} else {
			for _, node := range l.buckets {
				if revision < node.bucket.appliedRevision {
					continue
				}
				node.bucket.settleTo(effectiveAt)
				if revision > node.bucket.appliedRevision {
					node.bucket.appliedRevision = revision
				}
				if node.bucket.isFullAt(effectiveAt) {
					l.removeLocked(node)
				}
			}
		}
	}
}

// AllowInvalid records an invalid-key attempt for ip and returns (allowed, retryAfterSeconds).
// When allowed is false, the caller exceeded invalidKeyRpm and should receive 429 invalid_key_rate_limited.
func (l *invalidKeyLimiter) AllowInvalid(ip string, rpm, burst int, now time.Time) (bool, int) {
	allowed, retryAfter, _ := l.AllowInvalidWithSnapshot(ip, rpm, burst, 0, 0, now, now)
	return allowed, retryAfter
}

// AllowInvalidWithSnapshot records an invalid-key attempt for ip bound to a specific
// snapshot scopeEpoch, revision, and applied timestamp. When snapshotRevision is
// superseded in the same scope, staleRevision is true and no bucket is created or mutated.
func (l *invalidKeyLimiter) AllowInvalidWithSnapshot(ip string, rpm, burst int, scopeEpoch, snapshotRevision uint64, snapshotAppliedAt, now time.Time) (allowed bool, retryAfter int, staleRevision bool) {
	if l == nil || rpm <= 0 {
		return true, 0, false
	}
	if ip == "" {
		ip = "unknown"
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	if scopeEpoch > 0 && l.scopeEpoch > 0 && scopeEpoch != l.scopeEpoch {
		// Stale scope: do not mutate buckets and preserve the underlying auth/scope rejection.
		return true, 0, false
	}
	if snapshotRevision > 0 && l.appliedRevision > 0 && snapshotRevision < l.appliedRevision {
		// Superseded same-scope snapshot: do not create or mutate any bucket; caller must fence and reload.
		return true, 0, true
	}

	node, ok := l.buckets[ip]
	if !ok {
		if len(l.buckets) >= l.maxSize {
			l.evictExpiredFromTailLocked(now, 16)
		}
		for len(l.buckets) >= l.maxSize && l.tail != nil {
			l.removeLocked(l.tail)
		}
		node = &invalidIPBucket{
			ip:       ip,
			lastUsed: now,
		}
		node.bucket.init(rpm, burst, snapshotRevision, now)
		l.buckets[ip] = node
		l.pushFrontLocked(node)
		if l.tracked != nil {
			l.tracked.Store(int64(len(l.buckets)))
		}
	} else {
		effectiveAt := snapshotAppliedAt
		if effectiveAt.IsZero() {
			effectiveAt = now
		}
		node.bucket.transitionTo(rpm, burst, snapshotRevision, effectiveAt)
		node.bucket.settleTo(now)
		if now.After(node.lastUsed) {
			node.lastUsed = now
		}
		l.moveToFrontLocked(node)
	}

	if node.bucket.tokens < 1.0 {
		return false, retryAfterSeconds(1.0-node.bucket.tokens, node.bucket.rpm), false
	}
	node.bucket.tokens -= 1.0
	return true, 0, false
}

func (l *invalidKeyLimiter) sweepExpired(now time.Time) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.evictExpiredFromTailLocked(now, 0)
	l.mu.Unlock()
}

type inFlightLease struct {
	limiter *trafficLimiter
	state   *keyTrafficState
	once    sync.Once
}

func (l *inFlightLease) release() {
	if l == nil {
		return
	}
	l.once.Do(func() {
		if l.state != nil {
			l.state.inFlight.Add(-1)
		}
		l.limiter.activeInFlight.Add(-1)
	})
}

type trafficLimiter struct {
	activeInFlight atomic.Int64
	_              [56]byte

	rejectedRateLimit      atomic.Uint64
	rejectedConcurrency    atomic.Uint64
	rejectedBodyTooLarge   atomic.Uint64
	rejectedInvalidKeyRate atomic.Uint64
	rejectedCapacity       atomic.Uint64
	trackedKeys            atomic.Int64
	trackedInvalidIPs      atomic.Int64

	lastSweepUnixNano atomic.Int64
	scopeEpoch        atomic.Uint64
	appliedRevision   atomic.Uint64
	maxKeysPerShard   int

	shards     [trafficLimiterShards]keyTrafficShard
	invalidIPs *invalidKeyLimiter
}

func newTrafficLimiter() *trafficLimiter {
	return newTrafficLimiterWithCap(maxTrackedKeysPerShard)
}

func newTrafficLimiterWithCap(maxKeysPerShard int) *trafficLimiter {
	if maxKeysPerShard <= 0 {
		maxKeysPerShard = maxTrackedKeysPerShard
	}
	l := &trafficLimiter{maxKeysPerShard: maxKeysPerShard}
	for i := range l.shards {
		l.shards[i].entries = make(map[string]*keyTrafficState)
	}
	l.invalidIPs = newInvalidKeyLimiter(maxInvalidKeyIPBuckets, &l.trackedInvalidIPs)
	return l
}

func (l *trafficLimiter) shardKeyCap() int {
	if l != nil && l.maxKeysPerShard > 0 {
		return l.maxKeysPerShard
	}
	return maxTrackedKeysPerShard
}

func (l *trafficLimiter) shardFor(keyID string) *keyTrafficShard {
	// FNV-1a 64-bit inline hash (zero allocations).
	var h uint64 = 14695981039346656037
	for i := range len(keyID) {
		h ^= uint64(keyID[i])
		h *= 1099511628211
	}
	return &l.shards[h&(trafficLimiterShards-1)]
}

func (l *trafficLimiter) tryAcquireGlobal(maxConcurrent int) bool {
	if maxConcurrent <= 0 {
		l.activeInFlight.Add(1)
		return true
	}
	limit := int64(maxConcurrent)
	for {
		cur := l.activeInFlight.Load()
		if cur >= limit {
			return false
		}
		if l.activeInFlight.CompareAndSwap(cur, cur+1) {
			return true
		}
	}
}

type trafficAcquireResult struct {
	allowed           bool
	staleRevision     bool
	statusCode        int
	errorCode         string
	message           string
	ruleID            string
	policyRevision    int64
	retryAfterSeconds int
	release           func()
}

// acquire executes concurrency reservation (per-key and global) followed by
// per-key RPM token bucket admission in a single atomic decision. If RPM denies
// the request, the reserved concurrency slot is released immediately.
func (l *trafficLimiter) acquire(
	keyID string,
	globalMaxConcurrent int,
	keyTraffic *KeyTrafficLimits,
	scopeEpoch uint64,
	snapshotRevision uint64,
	snapshotAppliedAt time.Time,
	now time.Time,
) trafficAcquireResult {
	var keyMaxConcurrent, rpm, burst int
	var policyRev int64
	var rpmRuleID, concRuleID string
	if keyTraffic != nil {
		keyMaxConcurrent = keyTraffic.MaxConcurrent
		rpm = keyTraffic.RPM
		burst = keyTraffic.Burst
		policyRev = keyTraffic.PolicyRevision
		rpmRuleID = keyTraffic.RPMRuleID
		concRuleID = keyTraffic.ConcurrencyRuleID
	}

	// Fast path ONLY for unauthenticated/keyless requests (no canonical KeyID).
	// Every authenticated keyID MUST track per-key in-flight requests continuously
	// even when no per-key traffic rule is currently bound, so dynamically
	// attaching or tightening maxConcurrent immediately accounts for already-open
	// HTTP/SSE/WebSocket streams.
	if keyID == "" {
		if scopeEpoch > 0 {
			if curEpoch := l.scopeEpoch.Load(); curEpoch > 0 && scopeEpoch != curEpoch {
				return trafficAcquireResult{
					allowed:    false,
					statusCode: http.StatusServiceUnavailable,
					errorCode:  "policy_generation_mismatch",
					message:    "governance policy snapshot generation mismatch",
				}
			}
		}
		if snapshotRevision > 0 {
			if curRev := l.appliedRevision.Load(); curRev > 0 && snapshotRevision < curRev {
				return trafficAcquireResult{
					allowed:       false,
					staleRevision: true,
					statusCode:    http.StatusServiceUnavailable,
					errorCode:     "policy_snapshot_stale",
					message:       "governance policy snapshot superseded",
				}
			}
		}
		if scopeEpoch > 0 {
			if curEpoch := l.scopeEpoch.Load(); curEpoch > 0 && scopeEpoch != curEpoch {
				return trafficAcquireResult{
					allowed:    false,
					statusCode: http.StatusServiceUnavailable,
					errorCode:  "policy_generation_mismatch",
					message:    "governance policy snapshot generation mismatch",
				}
			}
		}
		if !l.tryAcquireGlobal(globalMaxConcurrent) {
			l.rejectedConcurrency.Add(1)
			return trafficAcquireResult{
				allowed:    false,
				statusCode: http.StatusServiceUnavailable,
				errorCode:  "global_concurrency_limit_exceeded",
				message:    "gateway global concurrency limit exceeded",
			}
		}
		lease := &inFlightLease{limiter: l}
		return trafficAcquireResult{
			allowed: true,
			release: lease.release,
		}
	}

	shard := l.shardFor(keyID)
	shard.mu.Lock()

	if scopeEpoch > 0 && shard.scopeEpoch > 0 && scopeEpoch != shard.scopeEpoch {
		shard.mu.Unlock()
		return trafficAcquireResult{
			allowed:    false,
			statusCode: http.StatusServiceUnavailable,
			errorCode:  "policy_generation_mismatch",
			message:    "governance policy snapshot generation mismatch",
		}
	}
	if snapshotRevision > 0 && shard.appliedRevision > 0 && snapshotRevision < shard.appliedRevision {
		shard.mu.Unlock()
		return trafficAcquireResult{
			allowed:       false,
			staleRevision: true,
			statusCode:    http.StatusServiceUnavailable,
			errorCode:     "policy_snapshot_stale",
			message:       "governance policy snapshot superseded",
		}
	}
	st := shard.entries[keyID]
	if keyMaxConcurrent > 0 && st != nil && st.inFlight.Load() >= int64(keyMaxConcurrent) {
		shard.mu.Unlock()
		l.rejectedConcurrency.Add(1)
		return trafficAcquireResult{
			allowed:        false,
			statusCode:     http.StatusTooManyRequests,
			errorCode:      "concurrency_limit_exceeded",
			message:        "API key concurrency limit exceeded",
			ruleID:         concRuleID,
			policyRevision: policyRev,
		}
	}

	if st == nil && !l.ensureShardCapacityLocked(shard, now) {
		shard.mu.Unlock()
		l.rejectedCapacity.Add(1)
		return trafficAcquireResult{
			allowed:    false,
			statusCode: http.StatusServiceUnavailable,
			errorCode:  "traffic_limiter_capacity_exceeded",
			message:    "gateway traffic limiter capacity exceeded",
		}
	}

	if !l.tryAcquireGlobal(globalMaxConcurrent) {
		shard.mu.Unlock()
		l.rejectedConcurrency.Add(1)
		return trafficAcquireResult{
			allowed:    false,
			statusCode: http.StatusServiceUnavailable,
			errorCode:  "global_concurrency_limit_exceeded",
			message:    "gateway global concurrency limit exceeded",
		}
	}

	if st == nil {
		st = &keyTrafficState{lastUsed: now}
		shard.entries[keyID] = st
		l.trackedKeys.Add(1)
	}

	if rpm > 0 {
		if !st.hasRPM {
			st.bucket.init(rpm, burst, snapshotRevision, now)
			st.hasRPM = true
		} else {
			effectiveAt := snapshotAppliedAt
			if effectiveAt.IsZero() {
				effectiveAt = now
			}
			st.bucket.transitionTo(rpm, burst, snapshotRevision, effectiveAt)
			st.bucket.settleTo(now)
		}
		if st.bucket.tokens < 1.0 {
			retryAfter := retryAfterSeconds(1.0-st.bucket.tokens, st.bucket.rpm)
			if now.After(st.lastUsed) {
				st.lastUsed = now
			}
			// Immediately release the tentatively reserved global slot so no slot leaks.
			l.activeInFlight.Add(-1)
			shard.mu.Unlock()
			l.rejectedRateLimit.Add(1)
			return trafficAcquireResult{
				allowed:           false,
				statusCode:        http.StatusTooManyRequests,
				errorCode:         "rate_limit_exceeded",
				message:           "API key rate limit exceeded",
				ruleID:            rpmRuleID,
				policyRevision:    policyRev,
				retryAfterSeconds: retryAfter,
			}
		}
		st.bucket.tokens -= 1.0
	}

	st.inFlight.Add(1)
	if now.After(st.lastUsed) {
		st.lastUsed = now
	}
	shard.mu.Unlock()

	lease := &inFlightLease{
		limiter: l,
		state:   st,
	}
	return trafficAcquireResult{
		allowed: true,
		release: lease.release,
	}
}
// acquireConcurrency reserves per-key and global concurrency slots without
// consuming RPM tokens. Callers MUST invoke release() (on rejection or request
// completion) and call commitRPM once non-traffic admission gates succeed.
func (l *trafficLimiter) acquireConcurrency(
	keyID string,
	globalMaxConcurrent int,
	keyTraffic *KeyTrafficLimits,
	scopeEpoch uint64,
	snapshotRevision uint64,
	now time.Time,
) trafficAcquireResult {
	var keyMaxConcurrent int
	var policyRev int64
	var concRuleID string
	if keyTraffic != nil {
		keyMaxConcurrent = keyTraffic.MaxConcurrent
		policyRev = keyTraffic.PolicyRevision
		concRuleID = keyTraffic.ConcurrencyRuleID
	}

	if keyID == "" {
		if scopeEpoch > 0 {
			if curEpoch := l.scopeEpoch.Load(); curEpoch > 0 && scopeEpoch != curEpoch {
				return trafficAcquireResult{
					allowed:    false,
					statusCode: http.StatusServiceUnavailable,
					errorCode:  "policy_generation_mismatch",
					message:    "governance policy snapshot generation mismatch",
				}
			}
		}
		if snapshotRevision > 0 {
			if curRev := l.appliedRevision.Load(); curRev > 0 && snapshotRevision < curRev {
				return trafficAcquireResult{
					allowed:       false,
					staleRevision: true,
					statusCode:    http.StatusServiceUnavailable,
					errorCode:     "policy_snapshot_stale",
					message:       "governance policy snapshot superseded",
				}
			}
		}
		if scopeEpoch > 0 {
			if curEpoch := l.scopeEpoch.Load(); curEpoch > 0 && scopeEpoch != curEpoch {
				return trafficAcquireResult{
					allowed:    false,
					statusCode: http.StatusServiceUnavailable,
					errorCode:  "policy_generation_mismatch",
					message:    "governance policy snapshot generation mismatch",
				}
			}
		}
		if !l.tryAcquireGlobal(globalMaxConcurrent) {
			l.rejectedConcurrency.Add(1)
			return trafficAcquireResult{
				allowed:    false,
				statusCode: http.StatusServiceUnavailable,
				errorCode:  "global_concurrency_limit_exceeded",
				message:    "gateway global concurrency limit exceeded",
			}
		}
		lease := &inFlightLease{limiter: l}
		return trafficAcquireResult{
			allowed: true,
			release: lease.release,
		}
	}

	shard := l.shardFor(keyID)
	shard.mu.Lock()

	if scopeEpoch > 0 && shard.scopeEpoch > 0 && scopeEpoch != shard.scopeEpoch {
		shard.mu.Unlock()
		return trafficAcquireResult{
			allowed:    false,
			statusCode: http.StatusServiceUnavailable,
			errorCode:  "policy_generation_mismatch",
			message:    "governance policy snapshot generation mismatch",
		}
	}
	if snapshotRevision > 0 && shard.appliedRevision > 0 && snapshotRevision < shard.appliedRevision {
		shard.mu.Unlock()
		return trafficAcquireResult{
			allowed:       false,
			staleRevision: true,
			statusCode:    http.StatusServiceUnavailable,
			errorCode:     "policy_snapshot_stale",
			message:       "governance policy snapshot superseded",
		}
	}
	st := shard.entries[keyID]
	if keyMaxConcurrent > 0 && st != nil && st.inFlight.Load() >= int64(keyMaxConcurrent) {
		shard.mu.Unlock()
		l.rejectedConcurrency.Add(1)
		return trafficAcquireResult{
			allowed:        false,
			statusCode:     http.StatusTooManyRequests,
			errorCode:      "concurrency_limit_exceeded",
			message:        "API key concurrency limit exceeded",
			ruleID:         concRuleID,
			policyRevision: policyRev,
		}
	}
	if st == nil && !l.ensureShardCapacityLocked(shard, now) {
		shard.mu.Unlock()
		l.rejectedCapacity.Add(1)
		return trafficAcquireResult{
			allowed:    false,
			statusCode: http.StatusServiceUnavailable,
			errorCode:  "traffic_limiter_capacity_exceeded",
			message:    "gateway traffic limiter capacity exceeded",
		}
	}
	if !l.tryAcquireGlobal(globalMaxConcurrent) {
		shard.mu.Unlock()
		l.rejectedConcurrency.Add(1)
		return trafficAcquireResult{
			allowed:    false,
			statusCode: http.StatusServiceUnavailable,
			errorCode:  "global_concurrency_limit_exceeded",
			message:    "gateway global concurrency limit exceeded",
		}
	}
	if st == nil {
		st = &keyTrafficState{lastUsed: now}
		shard.entries[keyID] = st
		l.trackedKeys.Add(1)
	}
	st.inFlight.Add(1)
	if now.After(st.lastUsed) {
		st.lastUsed = now
	}
	shard.mu.Unlock()

	lease := &inFlightLease{
		limiter: l,
		state:   st,
	}
	return trafficAcquireResult{
		allowed: true,
		release: lease.release,
	}
}

// commitRPM atomically consumes one RPM token for keyID after concurrency has
// been reserved and hard quota admission has validated snapshot currency and
// counter room.
func (l *trafficLimiter) commitRPM(
	keyID string,
	keyTraffic *KeyTrafficLimits,
	scopeEpoch uint64,
	snapshotRevision uint64,
	snapshotAppliedAt time.Time,
	now time.Time,
) trafficAcquireResult {
	if l == nil || keyID == "" || keyTraffic == nil || keyTraffic.RPM <= 0 {
		return trafficAcquireResult{allowed: true}
	}
	rpm := keyTraffic.RPM
	burst := keyTraffic.Burst
	policyRev := keyTraffic.PolicyRevision
	rpmRuleID := keyTraffic.RPMRuleID

	shard := l.shardFor(keyID)
	shard.mu.Lock()

	if scopeEpoch > 0 && shard.scopeEpoch > 0 && scopeEpoch != shard.scopeEpoch {
		shard.mu.Unlock()
		return trafficAcquireResult{
			allowed:    false,
			statusCode: http.StatusServiceUnavailable,
			errorCode:  "policy_generation_mismatch",
			message:    "governance policy snapshot generation mismatch",
		}
	}
	if snapshotRevision > 0 && shard.appliedRevision > 0 && snapshotRevision < shard.appliedRevision {
		shard.mu.Unlock()
		return trafficAcquireResult{
			allowed:       false,
			staleRevision: true,
			statusCode:    http.StatusServiceUnavailable,
			errorCode:     "policy_snapshot_stale",
			message:       "governance policy snapshot superseded",
		}
	}
	st := shard.entries[keyID]
	if st == nil {
		if !l.ensureShardCapacityLocked(shard, now) {
			shard.mu.Unlock()
			l.rejectedCapacity.Add(1)
			return trafficAcquireResult{
				allowed:    false,
				statusCode: http.StatusServiceUnavailable,
				errorCode:  "traffic_limiter_capacity_exceeded",
				message:    "gateway traffic limiter capacity exceeded",
			}
		}
		st = &keyTrafficState{lastUsed: now}
		shard.entries[keyID] = st
		l.trackedKeys.Add(1)
	}
	if !st.hasRPM {
		st.bucket.init(rpm, burst, snapshotRevision, now)
		st.hasRPM = true
	} else {
		effectiveAt := snapshotAppliedAt
		if effectiveAt.IsZero() {
			effectiveAt = now
		}
		st.bucket.transitionTo(rpm, burst, snapshotRevision, effectiveAt)
		st.bucket.settleTo(now)
	}
	if st.bucket.tokens < 1.0 {
		retryAfter := retryAfterSeconds(1.0-st.bucket.tokens, st.bucket.rpm)
		if now.After(st.lastUsed) {
			st.lastUsed = now
		}
		shard.mu.Unlock()
		l.rejectedRateLimit.Add(1)
		return trafficAcquireResult{
			allowed:           false,
			statusCode:        http.StatusTooManyRequests,
			errorCode:         "rate_limit_exceeded",
			message:           "API key rate limit exceeded",
			ruleID:            rpmRuleID,
			policyRevision:    policyRev,
			retryAfterSeconds: retryAfter,
		}
	}
	st.bucket.tokens -= 1.0
	if now.After(st.lastUsed) {
		st.lastUsed = now
	}
	shard.mu.Unlock()
	return trafficAcquireResult{allowed: true}
}

// refundRPM restores one previously committed RPM token if a subsequent
// pre-rename durable persistence write fails with 503.
func (l *trafficLimiter) refundRPM(keyID string, keyTraffic *KeyTrafficLimits, now time.Time) {
	if l == nil || keyID == "" || keyTraffic == nil || keyTraffic.RPM <= 0 {
		return
	}
	shard := l.shardFor(keyID)
	shard.mu.Lock()
	if st := shard.entries[keyID]; st != nil && st.hasRPM {
		st.bucket.tokens += 1.0
		if st.bucket.tokens > st.bucket.capacity {
			st.bucket.tokens = st.bucket.capacity
		}
		if now.After(st.lastUsed) {
			st.lastUsed = now
		}
	}
	shard.mu.Unlock()
}


// ensureShardCapacityLocked enforces the hard per-shard key cardinality cap
// before admitting a new canonical KeyID. It only reclaims idle entries with
// zero active in-flight requests whose RPM bucket is either absent or fully
// refilled; active entries and unrecovered RPM buckets are never evicted.
func (l *trafficLimiter) ensureShardCapacityLocked(shard *keyTrafficShard, now time.Time) bool {
	capLimit := l.shardKeyCap()
	if len(shard.entries) < capLimit {
		return true
	}
	for k, st := range shard.entries {
		if st.inFlight.Load() == 0 && (!st.hasRPM || st.bucket.isFullAt(now)) {
			delete(shard.entries, k)
			l.trackedKeys.Add(-1)
		}
	}
	return len(shard.entries) < capLimit
}

type keyRPMConfig struct {
	rpm   int
	burst int
}

// reconcileKeys reconciles per-key state on snapshot updates:
//   - Keys removed from the snapshot (!keep) clear any RPM bucket state
//     (including appliedRevision) and are deleted once idle (inFlight == 0).
//   - Keys with active RPM (cfg.rpm > 0) and an existing bucket transition at
//     effectiveAt using the old (rpm, capacity) before advancing appliedRevision.
//   - Keys remaining in the snapshot whose RPM rule was detached (keep && cfg.rpm <= 0)
//     settle to effectiveAt under the old rate and retain any unrecovered (non-full)
//     RPM bucket until it refills to full so detaching and reattaching RPM cannot
//     restore a full burst early or erase prior-rate accrual.
//   - Entries with active in-flight requests are never deleted mid-flight.
func (l *trafficLimiter) reconcileKeys(keyConfigs map[string]keyRPMConfig, scopeEpoch uint64, revision uint64, effectiveAt time.Time) {
	if l == nil {
		return
	}
	if scopeEpoch > 0 {
		prevEpoch := l.scopeEpoch.Swap(scopeEpoch)
		if prevEpoch != scopeEpoch {
			l.appliedRevision.Store(0)
		}
	}
	if revision > 0 {
		for {
			curRev := l.appliedRevision.Load()
			if revision <= curRev {
				break
			}
			if l.appliedRevision.CompareAndSwap(curRev, revision) {
				break
			}
		}
	}
	for i := range l.shards {
		shard := &l.shards[i]
		shard.mu.Lock()
		scopeChanged := scopeEpoch > 0 && shard.scopeEpoch != scopeEpoch
		if scopeChanged {
			shard.scopeEpoch = scopeEpoch
			shard.appliedRevision = 0
		}
		if revision > shard.appliedRevision {
			shard.appliedRevision = revision
		}
		for keyID, st := range shard.entries {
			cfg, keep := keyConfigs[keyID]
			if !keep || scopeChanged {
				st.hasRPM = false
				st.bucket = tokenBucketState{}
				if !keep {
					if st.inFlight.Load() == 0 {
						delete(shard.entries, keyID)
						l.trackedKeys.Add(-1)
					}
					continue
				}
			}
			if cfg.rpm > 0 {
				if st.hasRPM {
					st.bucket.transitionTo(cfg.rpm, cfg.burst, revision, effectiveAt)
				}
				continue
			}
			if st.hasRPM {
				if revision > 0 && revision < st.bucket.appliedRevision {
					continue
				}
				st.bucket.settleTo(effectiveAt)
				if revision > st.bucket.appliedRevision {
					st.bucket.appliedRevision = revision
				}
				if !st.bucket.isFullAt(effectiveAt) {
					continue
				}
				st.hasRPM = false
				st.bucket = tokenBucketState{}
			}
			if !st.hasRPM && st.inFlight.Load() == 0 {
				delete(shard.entries, keyID)
				l.trackedKeys.Add(-1)
			}
		}
		shard.mu.Unlock()
	}
}

// sweepIdle removes fully refilled idle key buckets and expired invalid-key IP buckets.
func (l *trafficLimiter) sweepIdle(now time.Time) {
	if l == nil {
		return
	}
	for i := range l.shards {
		shard := &l.shards[i]
		shard.mu.Lock()
		for keyID, st := range shard.entries {
			if st.inFlight.Load() == 0 && (!st.hasRPM || st.bucket.isFullAt(now)) {
				delete(shard.entries, keyID)
				l.trackedKeys.Add(-1)
			}
		}
		shard.mu.Unlock()
	}
	l.invalidIPs.sweepExpired(now)
}

func (l *trafficLimiter) maybeSweepIdle(now time.Time) {
	if l == nil {
		return
	}
	nowNano := now.UnixNano()
	prev := l.lastSweepUnixNano.Load()
	if prev != 0 && nowNano-prev < int64(trafficSweepMinInterval) {
		return
	}
	if l.lastSweepUnixNano.CompareAndSwap(prev, nowNano) {
		l.sweepIdle(now)
	}
}

func (l *trafficLimiter) reconcileInvalidKeys(scopeEpoch uint64, rpm, burst int, revision uint64, effectiveAt time.Time) {
	if l == nil || l.invalidIPs == nil {
		return
	}
	l.invalidIPs.reconcileConfig(scopeEpoch, rpm, burst, revision, effectiveAt)
}

func (l *trafficLimiter) recordInvalidKey(ip string, rpm, burst int, scopeEpoch, snapshotRevision uint64, snapshotAppliedAt, now time.Time) (allowed bool, retryAfter int, staleRevision bool) {
	if l == nil || rpm <= 0 {
		return true, 0, false
	}
	allowed, retryAfter, staleRevision = l.invalidIPs.AllowInvalidWithSnapshot(ip, rpm, burst, scopeEpoch, snapshotRevision, snapshotAppliedAt, now)
	if staleRevision {
		return true, 0, true
	}
	if !allowed {
		l.rejectedInvalidKeyRate.Add(1)
	}
	return allowed, retryAfter, false
}

func (l *trafficLimiter) recordBodyTooLarge() {
	if l != nil {
		l.rejectedBodyTooLarge.Add(1)
	}
}

type requestBodyLimitContextKey struct{}

type requestBodyLimitState struct {
	store      *PolicyStore
	decision   PolicyDecision
	limit      int64
	exceeded   atomic.Bool
	recordOnce sync.Once
}

func (s *requestBodyLimitState) isExceeded(err error) bool {
	if s == nil {
		return false
	}
	if s.exceeded.Load() {
		return true
	}
	var maxErr *http.MaxBytesError
	return errors.As(err, &maxErr)
}

func (s *requestBodyLimitState) recordRejectionOnce() {
	if s == nil {
		return
	}
	s.recordOnce.Do(func() {
		if s.store != nil {
			s.store.recordBodyTooLarge()
		}
	})
}

func requestBodyLimitStateFromContext(ctx context.Context) *requestBodyLimitState {
	if ctx == nil {
		return nil
	}
	state, _ := ctx.Value(requestBodyLimitContextKey{}).(*requestBodyLimitState)
	return state
}

type boundedBodyReader struct {
	rc    io.ReadCloser
	state *requestBodyLimitState
}

func (b *boundedBodyReader) Read(p []byte) (int, error) {
	n, err := b.rc.Read(p)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			b.state.exceeded.Store(true)
		}
	}
	return n, err
}

func (b *boundedBodyReader) Close() error {
	return b.rc.Close()
}

func bodyTooLargeDecision(decision PolicyDecision) PolicyDecision {
	return PolicyDecision{
		Allowed:        false,
		StatusCode:     http.StatusRequestEntityTooLarge,
		ErrorCode:      "request_body_too_large",
		Message:        "request body exceeds configured limit",
		RuleID:         decision.BodyLimitRuleID,
		PolicyRevision: decision.BodyLimitPolicyRevision,
		KeyID:          decision.KeyID,
		KeyDigest:      decision.KeyDigest,
		Revision:       decision.Revision,
	}
}

// readBoundedBody reads up to limit bytes from r without over-allocating beyond
// limit+1 bytes. If more than limit bytes are present, it returns *http.MaxBytesError.
func readBoundedBody(r io.Reader, limit int64) ([]byte, error) {
	const initialCap = 512
	initCap := limit + 1
	if initCap > initialCap {
		initCap = initialCap
	}
	if initCap < 1 {
		initCap = 1
	}
	buf := make([]byte, 0, int(initCap))
	for {
		if len(buf) == cap(buf) {
			if int64(len(buf)) > limit {
				return nil, &http.MaxBytesError{Limit: limit}
			}
			nextCap := int64(cap(buf)) * 2
			if nextCap > limit+1 {
				nextCap = limit + 1
			}
			grown := make([]byte, len(buf), int(nextCap))
			copy(grown, buf)
			buf = grown
		}
		n, err := r.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		if int64(len(buf)) > limit {
			return nil, &http.MaxBytesError{Limit: limit}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return buf, nil
			}
			return nil, err
		}
	}
}

// applyRequestBodyLimit enforces the two-tier body size contract after admission:
//   - Tier 1 (strict pre-admission): known Content-Length > limit is already
//     rejected before admission in PolicyStore.admitTraffic; unknown-length
//     (chunked) requests with limit <= maxChunkedPreReadBytes (4 MiB) are
//     bounded-preread here so oversized payloads fail deterministically with
//     413 request_body_too_large and 0 upstream bytes.
//   - Tier 2 (streaming amplification guard): unknown-length (chunked) requests
//     with limit > maxChunkedPreReadBytes stream through http.MaxBytesReader
//     and boundedBodyReader without buffering > 4 MiB in memory. Upstream is
//     guaranteed never to receive > limit bytes, and any stream that crosses
//     limit before upstream response headers are accepted/committed returns 413;
//     prefix bytes <= limit may reach upstream, and an early upstream response
//     whose headers are committed before limit is crossed is forwarded as-is
//     (overflow occurring after response headers are committed cannot be
//     converted retroactively into 413).
func (h *Handler) applyRequestBodyLimit(w http.ResponseWriter, r *http.Request, decision PolicyDecision) (*http.Request, bool) {
	if decision.BodyLimit <= 0 || r == nil || r.Body == nil || r.Body == http.NoBody {
		return r, true
	}
	if r.ContentLength < 0 && decision.BodyLimit <= maxChunkedPreReadBytes {
		origBody := r.Body
		limited := http.MaxBytesReader(w, origBody, decision.BodyLimit)
		bodyBytes, err := readBoundedBody(limited, decision.BodyLimit)
		if err != nil {
			_ = origBody.Close()
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				h.policyStore.recordBodyTooLarge()
				w.Header().Set("Connection", "close")
				writePolicyError(w, bodyTooLargeDecision(decision))
				return r, false
			}
			http.Error(w, "failed to read request body", http.StatusBadRequest)
			return r, false
		}
		_ = origBody.Close()

		cloned := r.Clone(r.Context())
		cloned.Header.Del("Transfer-Encoding")
		cloned.Header.Del("Content-Length")
		if len(bodyBytes) == 0 {
			cloned.Body = http.NoBody
			cloned.ContentLength = 0
		} else {
			cloned.Body = io.NopCloser(bytes.NewReader(bodyBytes))
			cloned.ContentLength = int64(len(bodyBytes))
			cloned.GetBody = func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(bodyBytes)), nil
			}
		}
		cloned.TransferEncoding = nil
		return cloned, true
	}

	state := &requestBodyLimitState{
		store:    h.policyStore,
		decision: bodyTooLargeDecision(decision),
		limit:    decision.BodyLimit,
	}
	ctx := context.WithValue(r.Context(), requestBodyLimitContextKey{}, state)
	wrapped := r.WithContext(ctx)
	wrapped.Body = &boundedBodyReader{
		rc:    http.MaxBytesReader(w, r.Body, decision.BodyLimit),
		state: state,
	}
	return wrapped, true
}
