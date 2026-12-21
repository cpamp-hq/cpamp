package ingress

import (
	"fmt"
	"math"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

const (
	MaxAnomalyIPBanFailureThreshold = 10000
	MaxAnomalyIPBanWindowSeconds    = 86400
	MaxAnomalyIPBanDurationSeconds  = 86400
	MinAnomalyIPBanTrackedIPs       = 64
	DefaultAnomalyIPBanTrackedIPs   = 4096
	MaxAnomalyIPBanTrackedIPs       = 4096

	ipBanOpportunisticEvictLimit = 16
)

// AnomalyIPBanSpec defines global anomaly-rate temporary IP ban settings.
type AnomalyIPBanSpec struct {
	RuleID             string   `json:"ruleId"`
	Enabled            bool     `json:"enabled"`
	FailureThreshold   int      `json:"failureThreshold"`
	WindowSeconds      int      `json:"windowSeconds"`
	BanDurationSeconds int      `json:"banDurationSeconds"`
	MaxTrackedIPs      int      `json:"maxTrackedIps,omitempty"`
	ExemptCIDRs        []string `json:"exemptCidrs,omitempty"`
}

type compiledAnomalyIPBan struct {
	ruleID           string
	enabled          bool
	failureThreshold int
	window           time.Duration
	banDuration      time.Duration
	maxTrackedIPs    int
	exemptPrefixes   []netip.Prefix
}

func validateAndCompileGlobalAnomalyIPBan(raw *AnomalyIPBanSpec) (*AnomalyIPBanSpec, *compiledAnomalyIPBan, error) {
	if raw == nil {
		return nil, nil, nil
	}
	const scopeDesc = "policy snapshot globalAccess.anomalyIpBan"
	if !isValidRuleID(raw.RuleID) {
		return nil, nil, fmt.Errorf("%s has invalid ruleId %q", scopeDesc, raw.RuleID)
	}
	if raw.FailureThreshold < 1 || raw.FailureThreshold > MaxAnomalyIPBanFailureThreshold {
		return nil, nil, fmt.Errorf("%s failureThreshold %d must be in [1, %d]", scopeDesc, raw.FailureThreshold, MaxAnomalyIPBanFailureThreshold)
	}
	if raw.WindowSeconds < 1 || raw.WindowSeconds > MaxAnomalyIPBanWindowSeconds {
		return nil, nil, fmt.Errorf("%s windowSeconds %d must be in [1, %d]", scopeDesc, raw.WindowSeconds, MaxAnomalyIPBanWindowSeconds)
	}
	if raw.BanDurationSeconds < 1 || raw.BanDurationSeconds > MaxAnomalyIPBanDurationSeconds {
		return nil, nil, fmt.Errorf("%s banDurationSeconds %d must be in [1, %d]", scopeDesc, raw.BanDurationSeconds, MaxAnomalyIPBanDurationSeconds)
	}
	if raw.MaxTrackedIPs != 0 && (raw.MaxTrackedIPs < MinAnomalyIPBanTrackedIPs || raw.MaxTrackedIPs > MaxAnomalyIPBanTrackedIPs) {
		return nil, nil, fmt.Errorf("%s maxTrackedIps %d must be 0 or in [%d, %d]", scopeDesc, raw.MaxTrackedIPs, MinAnomalyIPBanTrackedIPs, MaxAnomalyIPBanTrackedIPs)
	}
	exemptPrefixes, normCIDRs, err := ParseIPAccessCIDRs(raw.ExemptCIDRs)
	if err != nil {
		return nil, nil, fmt.Errorf("%s exemptCidrs: %w", scopeDesc, err)
	}
	if len(normCIDRs) == 0 {
		normCIDRs = nil
	}
	effMax := raw.MaxTrackedIPs
	if effMax <= 0 || effMax > MaxAnomalyIPBanTrackedIPs {
		effMax = DefaultAnomalyIPBanTrackedIPs
	}

	spec := &AnomalyIPBanSpec{
		RuleID:             raw.RuleID,
		Enabled:            raw.Enabled,
		FailureThreshold:   raw.FailureThreshold,
		WindowSeconds:      raw.WindowSeconds,
		BanDurationSeconds: raw.BanDurationSeconds,
		MaxTrackedIPs:      raw.MaxTrackedIPs,
		ExemptCIDRs:        normCIDRs,
	}
	compiled := &compiledAnomalyIPBan{
		ruleID:           raw.RuleID,
		enabled:          raw.Enabled,
		failureThreshold: raw.FailureThreshold,
		window:           time.Duration(raw.WindowSeconds) * time.Second,
		banDuration:      time.Duration(raw.BanDurationSeconds) * time.Second,
		maxTrackedIPs:    effMax,
		exemptPrefixes:   exemptPrefixes,
	}
	return spec, compiled, nil
}

func (c *compiledAnomalyIPBan) isExemptIP(clientIP string) bool {
	if c == nil || len(c.exemptPrefixes) == 0 {
		return false
	}
	addr, ok := parseRequestIP(clientIP)
	if !ok || !addr.IsValid() {
		return false
	}
	addr = addr.Unmap()
	for _, p := range c.exemptPrefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

func cloneAnomalyIPBanSpec(src *AnomalyIPBanSpec) *AnomalyIPBanSpec {
	if src == nil {
		return nil
	}
	cp := *src
	cp.ExemptCIDRs = slices.Clone(src.ExemptCIDRs)
	return &cp
}

func anomalyIPBanSpecsEqual(a, b *AnomalyIPBanSpec) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.RuleID == b.RuleID &&
		a.Enabled == b.Enabled &&
		a.FailureThreshold == b.FailureThreshold &&
		a.WindowSeconds == b.WindowSeconds &&
		a.BanDurationSeconds == b.BanDurationSeconds &&
		a.MaxTrackedIPs == b.MaxTrackedIPs &&
		slices.Equal(a.ExemptCIDRs, b.ExemptCIDRs)
}

type ipBanEntry struct {
	ip           string
	windowStart  time.Time
	failures     int
	banUntil     time.Time
	inBannedList bool
	prev         *ipBanEntry
	next         *ipBanEntry
}

func (e *ipBanEntry) isExpiredAt(now time.Time, cfg *compiledAnomalyIPBan) bool {
	if cfg == nil || !cfg.enabled {
		return true
	}
	if !e.banUntil.IsZero() {
		return !now.Before(e.banUntil)
	}
	if e.windowStart.IsZero() {
		return true
	}
	return now.Sub(e.windowStart) >= cfg.window
}

// ipBanTracker maintains bounded per-IP anomaly failure counters and temporary
// bans using a two-tier O(1) doubly-linked LRU capped at min(maxTrackedIPs, 4096).
// Active temporary bans are kept in a dedicated list so unbanned single-failure
// churn from distinct IPs evicts unbanned counters first rather than flushing
// active bans prematurely.
// Its mutex is a strict leaf lock (acyclic under applyMu -> quotaTransitionMu):
// never acquire any other lock while holding mu.
type ipBanTracker struct {
	mu              sync.Mutex
	entries         map[string]*ipBanEntry
	unbannedHead    *ipBanEntry // most recently used unbanned failure counter
	unbannedTail    *ipBanEntry // least recently used unbanned failure counter
	bannedHead      *ipBanEntry // most recently used active temporary ban
	bannedTail      *ipBanEntry // least recently used active temporary ban
	cfg             *compiledAnomalyIPBan
	scopeEpoch      uint64
	appliedRevision uint64
	maxSize         int
	tracked         atomic.Int64
}

func newIPBanTracker() *ipBanTracker {
	return &ipBanTracker{
		entries: make(map[string]*ipBanEntry),
		maxSize: DefaultAnomalyIPBanTrackedIPs,
	}
}

func (t *ipBanTracker) trackedCount() int64 {
	if t == nil {
		return 0
	}
	return t.tracked.Load()
}

func (t *ipBanTracker) listEndsLocked(banned bool) (**ipBanEntry, **ipBanEntry) {
	if banned {
		return &t.bannedHead, &t.bannedTail
	}
	return &t.unbannedHead, &t.unbannedTail
}

func (t *ipBanTracker) moveToFrontLocked(node *ipBanEntry, banned bool) {
	headPtr, _ := t.listEndsLocked(banned)
	if node.inBannedList == banned && node == *headPtr {
		return
	}
	t.unlinkLocked(node)
	t.pushFrontLocked(node, banned)
}

func (t *ipBanTracker) pushFrontLocked(node *ipBanEntry, banned bool) {
	headPtr, tailPtr := t.listEndsLocked(banned)
	node.inBannedList = banned
	node.prev = nil
	node.next = *headPtr
	if *headPtr != nil {
		(*headPtr).prev = node
	} else {
		*tailPtr = node
	}
	*headPtr = node
}

func (t *ipBanTracker) unlinkLocked(node *ipBanEntry) {
	headPtr, tailPtr := t.listEndsLocked(node.inBannedList)
	if node.prev != nil {
		node.prev.next = node.next
	} else {
		*headPtr = node.next
	}
	if node.next != nil {
		node.next.prev = node.prev
	} else {
		*tailPtr = node.prev
	}
	node.prev = nil
	node.next = nil
}

func (t *ipBanTracker) removeLocked(node *ipBanEntry) {
	t.unlinkLocked(node)
	delete(t.entries, node.ip)
	t.tracked.Store(int64(len(t.entries)))
}

func (t *ipBanTracker) clearLocked() {
	t.entries = make(map[string]*ipBanEntry)
	t.unbannedHead = nil
	t.unbannedTail = nil
	t.bannedHead = nil
	t.bannedTail = nil
	t.tracked.Store(0)
}

func (t *ipBanTracker) evictExpiredFromListTailLocked(tail *ipBanEntry, now time.Time, limit int) {
	checked := 0
	for cur := tail; cur != nil && (limit <= 0 || checked < limit); {
		prev := cur.prev
		checked++
		if cur.isExpiredAt(now, t.cfg) {
			t.removeLocked(cur)
		}
		cur = prev
	}
}

func (t *ipBanTracker) evictExpiredFromTailLocked(now time.Time, limit int) {
	t.evictExpiredFromListTailLocked(t.unbannedTail, now, limit)
	t.evictExpiredFromListTailLocked(t.bannedTail, now, limit)
}

func (t *ipBanTracker) evictOnePreferUnbannedLocked() bool {
	if t.unbannedTail != nil {
		t.removeLocked(t.unbannedTail)
		return true
	}
	if t.bannedTail != nil {
		t.removeLocked(t.bannedTail)
		return true
	}
	return false
}

func (t *ipBanTracker) reconcile(cfg *compiledAnomalyIPBan, scopeEpoch, revision uint64, now time.Time) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()

	if scopeEpoch > 0 {
		if scopeEpoch < t.scopeEpoch {
			return
		}
		if scopeEpoch > t.scopeEpoch {
			t.clearLocked()
			t.scopeEpoch = scopeEpoch
			t.appliedRevision = 0
		} else if revision > 0 && revision < t.appliedRevision {
			return
		}
	}
	if revision > t.appliedRevision {
		t.appliedRevision = revision
	}
	t.cfg = cfg
	if cfg == nil || !cfg.enabled {
		t.clearLocked()
		t.maxSize = DefaultAnomalyIPBanTrackedIPs
		return
	}
	effMax := cfg.maxTrackedIPs
	if effMax <= 0 || effMax > MaxAnomalyIPBanTrackedIPs {
		effMax = DefaultAnomalyIPBanTrackedIPs
	}
	t.maxSize = effMax

	for _, tail := range []*ipBanEntry{t.unbannedTail, t.bannedTail} {
		for cur := tail; cur != nil; {
			prev := cur.prev
			if cfg.isExemptIP(cur.ip) || cur.isExpiredAt(now, cfg) {
				t.removeLocked(cur)
			}
			cur = prev
		}
	}
	for len(t.entries) > t.maxSize {
		if !t.evictOnePreferUnbannedLocked() {
			break
		}
	}
}

func ceilRetryAfterSeconds(d time.Duration) int {
	if d <= 0 {
		return 1
	}
	secs := int(math.Ceil(d.Seconds()))
	if secs < 1 {
		return 1
	}
	return secs
}

func (t *ipBanTracker) checkBanned(ip string, scopeEpoch uint64, now time.Time) (banned bool, retryAfterSec int, ruleID string) {
	if t == nil || ip == "" {
		return false, 0, ""
	}
	addr, ok := parseRequestIP(ip)
	if !ok || !addr.IsValid() {
		return false, 0, ""
	}
	ip = addr.String()

	t.mu.Lock()
	defer t.mu.Unlock()

	if scopeEpoch > 0 && t.scopeEpoch != 0 && scopeEpoch != t.scopeEpoch {
		return false, 0, ""
	}
	cfg := t.cfg
	if cfg == nil || !cfg.enabled || cfg.isExemptIP(ip) {
		return false, 0, ""
	}
	node, ok := t.entries[ip]
	if !ok {
		return false, 0, ""
	}
	if !node.banUntil.IsZero() {
		if now.Before(node.banUntil) {
			t.moveToFrontLocked(node, true)
			return true, ceilRetryAfterSeconds(node.banUntil.Sub(now)), cfg.ruleID
		}
		t.removeLocked(node)
		return false, 0, ""
	}
	if node.isExpiredAt(now, cfg) {
		t.removeLocked(node)
	}
	return false, 0, ""
}

func (t *ipBanTracker) isBanned(ip string, scopeEpoch uint64, now time.Time) bool {
	if t == nil || ip == "" {
		return false
	}
	addr, ok := parseRequestIP(ip)
	if !ok || !addr.IsValid() {
		return false
	}
	ip = addr.String()

	t.mu.Lock()
	defer t.mu.Unlock()

	if scopeEpoch != 0 && t.scopeEpoch != 0 && t.scopeEpoch != scopeEpoch {
		return false
	}
	cfg := t.cfg
	if cfg == nil || !cfg.enabled || cfg.isExemptIP(ip) {
		return false
	}
	node, ok := t.entries[ip]
	if !ok || node.banUntil.IsZero() {
		return false
	}
	return now.Before(node.banUntil)
}

func (t *ipBanTracker) recordFailure(ip string, scopeEpoch uint64, now time.Time) (banned bool, retryAfterSec int, ruleID string) {
	if t == nil || ip == "" {
		return false, 0, ""
	}
	addr, ok := parseRequestIP(ip)
	if !ok || !addr.IsValid() {
		return false, 0, ""
	}
	ip = addr.String()

	t.mu.Lock()
	defer t.mu.Unlock()

	if scopeEpoch > 0 && t.scopeEpoch != 0 && scopeEpoch != t.scopeEpoch {
		return false, 0, ""
	}
	cfg := t.cfg
	if cfg == nil || !cfg.enabled || cfg.isExemptIP(ip) {
		return false, 0, ""
	}
	node, ok := t.entries[ip]
	if !ok {
		if len(t.entries) >= t.maxSize {
			t.evictExpiredFromTailLocked(now, ipBanOpportunisticEvictLimit)
		}
		for len(t.entries) >= t.maxSize {
			if t.unbannedTail != nil {
				t.removeLocked(t.unbannedTail)
				continue
			}
			// Table is completely full of active temporary bans. If this first
			// failure does not itself trigger an immediate ban (threshold > 1),
			// protect active bans instead of evicting them for single-hit churn.
			if cfg.failureThreshold > 1 {
				return false, 0, ""
			}
			if t.bannedTail != nil {
				t.removeLocked(t.bannedTail)
				continue
			}
			break
		}
		node = &ipBanEntry{
			ip:          ip,
			windowStart: now,
			failures:    1,
		}
		t.entries[ip] = node
		if node.failures >= cfg.failureThreshold {
			node.banUntil = now.Add(cfg.banDuration)
			t.pushFrontLocked(node, true)
			t.tracked.Store(int64(len(t.entries)))
			return true, ceilRetryAfterSeconds(cfg.banDuration), cfg.ruleID
		}
		t.pushFrontLocked(node, false)
		t.tracked.Store(int64(len(t.entries)))
		return false, 0, ""
	}
	if !node.banUntil.IsZero() && now.Before(node.banUntil) {
		t.moveToFrontLocked(node, true)
		return true, ceilRetryAfterSeconds(node.banUntil.Sub(now)), cfg.ruleID
	}
	if !node.banUntil.IsZero() || node.windowStart.IsZero() || now.Sub(node.windowStart) >= cfg.window || now.Before(node.windowStart) {
		node.banUntil = time.Time{}
		node.windowStart = now
		node.failures = 1
	} else {
		node.failures++
	}
	if node.failures >= cfg.failureThreshold {
		node.banUntil = now.Add(cfg.banDuration)
		t.moveToFrontLocked(node, true)
		return true, ceilRetryAfterSeconds(cfg.banDuration), cfg.ruleID
	}
	t.moveToFrontLocked(node, false)
	return false, 0, ""
}

func (t *ipBanTracker) sweepExpired(now time.Time) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.evictExpiredFromTailLocked(now, 0)
	t.mu.Unlock()
}
