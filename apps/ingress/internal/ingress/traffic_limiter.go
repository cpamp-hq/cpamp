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

	trafficLimiterShards      = 64
	maxTrackedKeysPerShard    = 1024
	maxTrackedModelsPerShard  = 1024
	maxInvalidKeyIPBuckets    = 4096
	maxGlobalIPLimiterBuckets = 4096
	MaxModelTrafficLimits     = 32

	trafficSweepMinInterval = 30 * time.Second
)

// GlobalTrafficLimits defines global ingress traffic limits applied across
// governed gateway requests.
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

// IsZero reports whether all global traffic limits are unset (zero).
func (g GlobalTrafficLimits) IsZero() bool {
	return g.MaxConcurrentRequests == 0 &&
		g.MaxRequestBodyBytes == 0 &&
		g.InvalidKeyRPM == 0 &&
		g.InvalidKeyBurst == 0 &&
		g.GlobalRPM == 0 &&
		g.GlobalBurst == 0 &&
		g.GlobalRPS == 0 &&
		g.GlobalRPSBurst == 0 &&
		g.MaxWSConnections == 0 &&
		g.IPRPM == 0 &&
		g.IPBurst == 0 &&
		g.IPRPS == 0 &&
		g.IPRPSBurst == 0 &&
		g.IPMaxConcurrent == 0 &&
		g.QueueMaxDepth == 0 &&
		g.QueueTimeoutMs == 0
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
	if g.GlobalRPM < 0 {
		return fmt.Errorf("globalTraffic.globalRpm must not be negative (%d)", g.GlobalRPM)
	}
	if g.GlobalBurst < 0 {
		return fmt.Errorf("globalTraffic.globalBurst must not be negative (%d)", g.GlobalBurst)
	}
	if g.GlobalBurst > 0 && g.GlobalRPM <= 0 {
		return fmt.Errorf("globalTraffic.globalBurst (%d) requires globalTraffic.globalRpm > 0", g.GlobalBurst)
	}
	if g.GlobalRPS < 0 {
		return fmt.Errorf("globalTraffic.globalRps must not be negative (%d)", g.GlobalRPS)
	}
	if g.GlobalRPSBurst < 0 {
		return fmt.Errorf("globalTraffic.globalRpsBurst must not be negative (%d)", g.GlobalRPSBurst)
	}
	if g.GlobalRPSBurst > 0 && g.GlobalRPS <= 0 {
		return fmt.Errorf("globalTraffic.globalRpsBurst (%d) requires globalTraffic.globalRps > 0", g.GlobalRPSBurst)
	}
	if g.MaxWSConnections < 0 {
		return fmt.Errorf("globalTraffic.maxWsConnections must not be negative (%d)", g.MaxWSConnections)
	}
	if g.IPRPM < 0 {
		return fmt.Errorf("globalTraffic.ipRpm must not be negative (%d)", g.IPRPM)
	}
	if g.IPBurst < 0 {
		return fmt.Errorf("globalTraffic.ipBurst must not be negative (%d)", g.IPBurst)
	}
	if g.IPBurst > 0 && g.IPRPM <= 0 {
		return fmt.Errorf("globalTraffic.ipBurst (%d) requires globalTraffic.ipRpm > 0", g.IPBurst)
	}
	if g.IPRPS < 0 {
		return fmt.Errorf("globalTraffic.ipRps must not be negative (%d)", g.IPRPS)
	}
	if g.IPRPSBurst < 0 {
		return fmt.Errorf("globalTraffic.ipRpsBurst must not be negative (%d)", g.IPRPSBurst)
	}
	if g.IPRPSBurst > 0 && g.IPRPS <= 0 {
		return fmt.Errorf("globalTraffic.ipRpsBurst (%d) requires globalTraffic.ipRps > 0", g.IPRPSBurst)
	}
	if g.IPMaxConcurrent < 0 {
		return fmt.Errorf("globalTraffic.ipMaxConcurrent must not be negative (%d)", g.IPMaxConcurrent)
	}
	if g.QueueMaxDepth < 0 || g.QueueMaxDepth > MaxGlobalQueueDepth {
		return fmt.Errorf("globalTraffic.queueMaxDepth %d must be in [0, %d]", g.QueueMaxDepth, MaxGlobalQueueDepth)
	}
	if g.QueueTimeoutMs < 0 || g.QueueTimeoutMs > MaxQueueTimeoutMS {
		return fmt.Errorf("globalTraffic.queueTimeoutMs %d must be in [0, %d]", g.QueueTimeoutMs, MaxQueueTimeoutMS)
	}
	if (g.QueueMaxDepth > 0) != (g.QueueTimeoutMs > 0) {
		return errors.New("globalTraffic.queueMaxDepth and globalTraffic.queueTimeoutMs must both be positive or both be zero")
	}
	if g.QueueMaxDepth > 0 && g.MaxConcurrentRequests <= 0 && g.IPMaxConcurrent <= 0 {
		return errors.New("globalTraffic queue requires maxConcurrentRequests > 0 or ipMaxConcurrent > 0")
	}
	return nil
}

// ModelTrafficSpec defines per-model traffic limits attached to a key.
// Dynamically enabling per-model concurrency (MaxConcurrent > 0) governs
// subsequent new admissions without preempting already-admitted in-flight
// requests; request-body model extraction runs only while a model ACL,
// model-scoped quota, or per-model traffic limit is active.
type ModelTrafficSpec struct {
	RuleID        string `json:"ruleId"`
	Model         string `json:"model"`
	RPM           int    `json:"rpm,omitempty"`
	Burst         int    `json:"burst,omitempty"`
	RPS           int    `json:"rps,omitempty"`
	RPSBurst      int    `json:"rpsBurst,omitempty"`
	MaxConcurrent int    `json:"maxConcurrent,omitempty"`
}

// KeyTrafficLimits defines per-key traffic limits bound to a canonical API key.
type KeyTrafficLimits struct {
	PolicyID            string             `json:"policyId,omitempty"`
	PolicyRevision      int64              `json:"policyRevision,omitempty"`
	RPM                 int                `json:"rpm,omitempty"`
	Burst               int                `json:"burst,omitempty"`
	RPS                 int                `json:"rps,omitempty"`
	RPSBurst            int                `json:"rpsBurst,omitempty"`
	MaxConcurrent       int                `json:"maxConcurrent,omitempty"`
	MaxWSConnections    int                `json:"maxWsConnections,omitempty"`
	MaxRequestBodyBytes int64              `json:"maxRequestBodyBytes,omitempty"`
	RPMRuleID           string             `json:"rpmRuleId,omitempty"`
	RPSRuleID           string             `json:"rpsRuleId,omitempty"`
	ConcurrencyRuleID   string             `json:"concurrencyRuleId,omitempty"`
	WSConnectionsRuleID string             `json:"wsConnectionsRuleId,omitempty"`
	BodySizeRuleID      string             `json:"bodySizeRuleId,omitempty"`
	ModelLimits         []ModelTrafficSpec `json:"modelLimits,omitempty"`
	QueueMaxDepth       int                `json:"queueMaxDepth,omitempty"`
	QueueTimeoutMs      int                `json:"queueTimeoutMs,omitempty"`
}

// IsZero reports whether all per-key traffic limit fields are empty/zero.
func (k KeyTrafficLimits) IsZero() bool {
	return k.PolicyID == "" &&
		k.PolicyRevision == 0 &&
		k.RPM == 0 &&
		k.Burst == 0 &&
		k.RPS == 0 &&
		k.RPSBurst == 0 &&
		k.MaxConcurrent == 0 &&
		k.MaxWSConnections == 0 &&
		k.MaxRequestBodyBytes == 0 &&
		k.RPMRuleID == "" &&
		k.RPSRuleID == "" &&
		k.ConcurrencyRuleID == "" &&
		k.WSConnectionsRuleID == "" &&
		k.BodySizeRuleID == "" &&
		len(k.ModelLimits) == 0 &&
		k.QueueMaxDepth == 0 &&
		k.QueueTimeoutMs == 0
}

func validateKeyTrafficLimits(keyID string, k *KeyTrafficLimits) error {
	if k == nil {
		return nil
	}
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
	if k.RPS < 0 {
		return fmt.Errorf("policy snapshot key %q has negative traffic.rps %d", keyID, k.RPS)
	}
	if k.RPSBurst < 0 {
		return fmt.Errorf("policy snapshot key %q has negative traffic.rpsBurst %d", keyID, k.RPSBurst)
	}
	if k.RPSBurst > 0 && k.RPS <= 0 {
		return fmt.Errorf("policy snapshot key %q has traffic.rpsBurst %d without traffic.rps > 0", keyID, k.RPSBurst)
	}
	if k.MaxConcurrent < 0 {
		return fmt.Errorf("policy snapshot key %q has negative traffic.maxConcurrent %d", keyID, k.MaxConcurrent)
	}
	if k.MaxWSConnections < 0 {
		return fmt.Errorf("policy snapshot key %q has negative traffic.maxWsConnections %d", keyID, k.MaxWSConnections)
	}
	if k.MaxRequestBodyBytes < 0 {
		return fmt.Errorf("policy snapshot key %q has negative traffic.maxRequestBodyBytes %d", keyID, k.MaxRequestBodyBytes)
	}
	if k.MaxRequestBodyBytes > MaxRequestBodyBytesLimit {
		return fmt.Errorf("policy snapshot key %q traffic.maxRequestBodyBytes %d exceeds maximum %d", keyID, k.MaxRequestBodyBytes, MaxRequestBodyBytesLimit)
	}
	if len(k.ModelLimits) > MaxModelTrafficLimits {
		return fmt.Errorf("policy snapshot key %q traffic.modelLimits count %d exceeds maximum %d", keyID, len(k.ModelLimits), MaxModelTrafficLimits)
	}
	seenModels := make(map[string]struct{}, len(k.ModelLimits))
	for i := range k.ModelLimits {
		ml := &k.ModelLimits[i]
		if !isValidRuleID(ml.RuleID) {
			return fmt.Errorf("policy snapshot key %q traffic.modelLimits[%d] has invalid ruleId %q", keyID, i, ml.RuleID)
		}
		canonModel, err := CanonicalizeRequestedModel(ml.Model)
		if err != nil {
			return fmt.Errorf("policy snapshot key %q traffic.modelLimits[%d] invalid model %q: %w", keyID, i, ml.Model, err)
		}
		if _, dup := seenModels[canonModel]; dup {
			return fmt.Errorf("policy snapshot key %q traffic.modelLimits has duplicate canonical model %q", keyID, canonModel)
		}
		seenModels[canonModel] = struct{}{}
		if ml.RPM < 0 || ml.Burst < 0 || ml.RPS < 0 || ml.RPSBurst < 0 || ml.MaxConcurrent < 0 {
			return fmt.Errorf("policy snapshot key %q traffic.modelLimits[%d] contains negative limit", keyID, i)
		}
		if ml.Burst > 0 && ml.RPM <= 0 {
			return fmt.Errorf("policy snapshot key %q traffic.modelLimits[%d] burst requires rpm > 0", keyID, i)
		}
		if ml.RPSBurst > 0 && ml.RPS <= 0 {
			return fmt.Errorf("policy snapshot key %q traffic.modelLimits[%d] rpsBurst requires rps > 0", keyID, i)
		}
		if ml.RPM == 0 && ml.RPS == 0 && ml.MaxConcurrent == 0 {
			return fmt.Errorf("policy snapshot key %q traffic.modelLimits[%d] requires at least one positive limit", keyID, i)
		}
		ml.Model = canonModel
	}
	if k.QueueMaxDepth < 0 || k.QueueMaxDepth > MaxKeyQueueDepth {
		return fmt.Errorf("policy snapshot key %q traffic.queueMaxDepth %d must be in [0, %d]", keyID, k.QueueMaxDepth, MaxKeyQueueDepth)
	}
	if k.QueueTimeoutMs < 0 || k.QueueTimeoutMs > MaxQueueTimeoutMS {
		return fmt.Errorf("policy snapshot key %q traffic.queueTimeoutMs %d must be in [0, %d]", keyID, k.QueueTimeoutMs, MaxQueueTimeoutMS)
	}
	if (k.QueueMaxDepth > 0) != (k.QueueTimeoutMs > 0) {
		return fmt.Errorf("policy snapshot key %q traffic.queueMaxDepth and traffic.queueTimeoutMs must both be positive or both be zero", keyID)
	}
	if k.QueueMaxDepth > 0 {
		hasConcurrencyLimit := k.MaxConcurrent > 0
		if !hasConcurrencyLimit {
			for _, ml := range k.ModelLimits {
				if ml.MaxConcurrent > 0 {
					hasConcurrencyLimit = true
					break
				}
			}
		}
		if !hasConcurrencyLimit {
			return fmt.Errorf("policy snapshot key %q traffic queue requires maxConcurrent > 0 or a modelLimits maxConcurrent > 0", keyID)
		}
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
	if g.GlobalRPM < 0 {
		g.GlobalRPM = 0
	}
	if g.GlobalBurst < 0 || g.GlobalRPM <= 0 {
		g.GlobalBurst = 0
	}
	if g.GlobalRPS < 0 {
		g.GlobalRPS = 0
	}
	if g.GlobalRPSBurst < 0 || g.GlobalRPS <= 0 {
		g.GlobalRPSBurst = 0
	}
	if g.MaxWSConnections < 0 {
		g.MaxWSConnections = 0
	}
	if g.IPRPM < 0 {
		g.IPRPM = 0
	}
	if g.IPBurst < 0 || g.IPRPM <= 0 {
		g.IPBurst = 0
	}
	if g.IPRPS < 0 {
		g.IPRPS = 0
	}
	if g.IPRPSBurst < 0 || g.IPRPS <= 0 {
		g.IPRPSBurst = 0
	}
	if g.IPMaxConcurrent < 0 {
		g.IPMaxConcurrent = 0
	}
	if g.QueueMaxDepth < 0 {
		g.QueueMaxDepth = 0
	} else if g.QueueMaxDepth > MaxGlobalQueueDepth {
		g.QueueMaxDepth = MaxGlobalQueueDepth
	}
	if g.QueueTimeoutMs < 0 {
		g.QueueTimeoutMs = 0
	} else if g.QueueTimeoutMs > MaxQueueTimeoutMS {
		g.QueueTimeoutMs = MaxQueueTimeoutMS
	}
	if (g.QueueMaxDepth > 0) != (g.QueueTimeoutMs > 0) {
		g.QueueMaxDepth = 0
		g.QueueTimeoutMs = 0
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

func mergeRateAndBurst(defRate, defBurst, snapRate, snapBurst int) (int, int) {
	switch {
	case defRate > 0 && snapRate > 0:
		return min(defRate, snapRate), min(effectiveBurst(defRate, defBurst), effectiveBurst(snapRate, snapBurst))
	case defRate > 0:
		return defRate, defBurst
	case snapRate > 0:
		return snapRate, snapBurst
	default:
		return 0, 0
	}
}

// mergeGlobalTrafficLimits combines environment/config defaults with snapshot
// global limits by selecting the stricter positive limit for each field.
func mergeGlobalTrafficLimits(def GlobalTrafficLimits, snap *GlobalTrafficLimits) GlobalTrafficLimits {
	if snap == nil {
		if (def.QueueMaxDepth > 0) != (def.QueueTimeoutMs > 0) || (def.MaxConcurrentRequests <= 0 && def.IPMaxConcurrent <= 0) {
			def.QueueMaxDepth = 0
			def.QueueTimeoutMs = 0
		}
		return def
	}
	merged := GlobalTrafficLimits{
		MaxConcurrentRequests: minPositiveInt(def.MaxConcurrentRequests, snap.MaxConcurrentRequests),
		MaxRequestBodyBytes:   minPositiveInt64(def.MaxRequestBodyBytes, snap.MaxRequestBodyBytes),
		MaxWSConnections:      minPositiveInt(def.MaxWSConnections, snap.MaxWSConnections),
		IPMaxConcurrent:       minPositiveInt(def.IPMaxConcurrent, snap.IPMaxConcurrent),
		QueueMaxDepth:         minPositiveInt(def.QueueMaxDepth, snap.QueueMaxDepth),
		QueueTimeoutMs:        minPositiveInt(def.QueueTimeoutMs, snap.QueueTimeoutMs),
	}
	if (merged.QueueMaxDepth > 0) != (merged.QueueTimeoutMs > 0) || (merged.MaxConcurrentRequests <= 0 && merged.IPMaxConcurrent <= 0) {
		merged.QueueMaxDepth = 0
		merged.QueueTimeoutMs = 0
	}
	merged.InvalidKeyRPM, merged.InvalidKeyBurst = mergeRateAndBurst(def.InvalidKeyRPM, def.InvalidKeyBurst, snap.InvalidKeyRPM, snap.InvalidKeyBurst)
	merged.GlobalRPM, merged.GlobalBurst = mergeRateAndBurst(def.GlobalRPM, def.GlobalBurst, snap.GlobalRPM, snap.GlobalBurst)
	merged.GlobalRPS, merged.GlobalRPSBurst = mergeRateAndBurst(def.GlobalRPS, def.GlobalRPSBurst, snap.GlobalRPS, snap.GlobalRPSBurst)
	merged.IPRPM, merged.IPBurst = mergeRateAndBurst(def.IPRPM, def.IPBurst, snap.IPRPM, snap.IPBurst)
	merged.IPRPS, merged.IPRPSBurst = mergeRateAndBurst(def.IPRPS, def.IPRPSBurst, snap.IPRPS, snap.IPRPSBurst)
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
	if addr, err := netip.ParseAddr(trimmed); err == nil {
		return addr.WithZone("").Unmap(), true
	}
	if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
		if addr, err := netip.ParseAddr(trimmed[1 : len(trimmed)-1]); err == nil {
			return addr.WithZone("").Unmap(), true
		}
	}
	if host, _, err := net.SplitHostPort(trimmed); err == nil {
		if addr, err := netip.ParseAddr(strings.TrimSpace(host)); err == nil {
			return addr.WithZone("").Unmap(), true
		}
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
	ip, _ := ResolveClientIPWithMeta(r, trustedProxies)
	return ip
}

// ResolveClientIPWithMeta determines the effective client IP using the exact
// same X-Forwarded-For / X-Real-IP resolution logic as ResolveClientIP and
// reports proxyUntrustedFallback=true whenever a trusted reverse proxy sent
// missing, malformed, or proxy-only forwarding headers (or the peer IP could
// not be parsed), so anomaly IP ban logic never bans a shared proxy/NAT gateway.
func ResolveClientIPWithMeta(r *http.Request, trustedProxies []netip.Prefix) (ip string, proxyUntrustedFallback bool) {
	if r == nil {
		return "", true
	}
	remoteAddr, ok := parseRequestIP(r.RemoteAddr)
	if !ok {
		return strings.TrimSpace(r.RemoteAddr), true
	}
	if len(trustedProxies) == 0 || !isTrustedProxyIP(remoteAddr, trustedProxies) {
		return remoteAddr.String(), false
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
					return hopIP.String(), false
				}
				if idx < 0 {
					break
				}
				rem = rem[:idx]
			}
		}
		if lastValid.IsValid() {
			return lastValid.String(), true
		}
		return remoteAddr.String(), true
	}

	realIPHeaders := r.Header.Values("X-Real-IP")
	if len(realIPHeaders) == 1 {
		if realIP, valid := parseRequestIP(realIPHeaders[0]); valid {
			return realIP.String(), isTrustedProxyIP(realIP, trustedProxies)
		}
	}
	return remoteAddr.String(), true
}

type tokenBucketState struct {
	tokens          float64
	lastRefill      time.Time
	rpm             int
	capacity        float64
	appliedRevision uint64
	perSecond       bool
}

func (b *tokenBucketState) ratePerSec() float64 {
	if b.rpm <= 0 {
		return 0
	}
	if b.perSecond {
		return float64(b.rpm)
	}
	return float64(b.rpm) / 60.0
}

func (b *tokenBucketState) init(rpm, burst int, revision uint64, now time.Time) {
	capVal := float64(effectiveBurst(rpm, burst))
	b.tokens = capVal
	b.lastRefill = now
	b.rpm = rpm
	b.capacity = capVal
	b.appliedRevision = revision
	b.perSecond = false
}

func (b *tokenBucketState) initRate(rate, burst int, perSecond bool, revision uint64, now time.Time) {
	capVal := float64(effectiveBurst(rate, burst))
	b.tokens = capVal
	b.lastRefill = now
	b.rpm = rate
	b.capacity = capVal
	b.appliedRevision = revision
	b.perSecond = perSecond
}

// settleTo accrues tokens up to at using the bucket's active (rate, capacity).
// It never moves lastRefill backwards when !at.After(b.lastRefill).
func (b *tokenBucketState) settleTo(at time.Time) {
	if b.rpm > 0 && b.capacity > 0 && at.After(b.lastRefill) {
		b.tokens += at.Sub(b.lastRefill).Seconds() * b.ratePerSec()
		if b.tokens > b.capacity {
			b.tokens = b.capacity
		}
		if b.tokens < 0 {
			b.tokens = 0
		}
		b.lastRefill = at
	}
}

func (b *tokenBucketState) transitionTo(rpm, burst int, revision uint64, effectiveAt time.Time) {
	b.transitionToRate(rpm, burst, b.perSecond, revision, effectiveAt)
}

// transitionToRate migrates the bucket to (rate, burst, perSecond) at effectiveAt,
// settling any prior elapsed time using the old (rate, capacity) while enforcing
// monotonic snapshot revisions and monotonic lastRefill timestamps.
func (b *tokenBucketState) transitionToRate(rate, burst int, perSecond bool, revision uint64, effectiveAt time.Time) {
	if revision > 0 && revision < b.appliedRevision {
		return
	}
	newCap := float64(effectiveBurst(rate, burst))
	if b.rpm == rate && b.capacity == newCap && b.perSecond == perSecond {
		if revision > b.appliedRevision {
			b.appliedRevision = revision
		}
		return
	}

	b.settleTo(effectiveAt)
	if effectiveAt.After(b.lastRefill) {
		b.lastRefill = effectiveAt
	}
	b.rpm = rate
	b.capacity = newCap
	b.perSecond = perSecond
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
	projected := b.tokens + elapsed.Seconds()*b.ratePerSec()
	return projected >= b.capacity
}

func retryAfterSeconds(deficit float64, rpm int) int {
	return retryAfterSecondsForRate(deficit, rpm, false)
}

func retryAfterSecondsForRate(deficit float64, rate int, perSecond bool) int {
	if rate <= 0 || deficit <= 0 {
		return 1
	}
	var waitSec float64
	if perSecond {
		waitSec = deficit / float64(rate)
	} else {
		waitSec = deficit * 60.0 / float64(rate)
	}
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
	inFlight  atomic.Int64
	wsConns   atomic.Int64
	hasRPM    bool
	bucket    tokenBucketState
	hasRPS    bool
	rpsBucket tokenBucketState
	lastUsed  time.Time
}

type keyTrafficShard struct {
	mu              sync.Mutex
	entries         map[string]*keyTrafficState
	scopeEpoch      uint64
	appliedRevision uint64
	_               [32]byte // cache-line padding to minimize false sharing across shards
}

type modelTrafficKey struct {
	keyID string
	model string
}

type modelTrafficState struct {
	inFlight  atomic.Int64
	hasRPM    bool
	rpmBucket tokenBucketState
	hasRPS    bool
	rpsBucket tokenBucketState
	lastUsed  time.Time
}

type modelTrafficShard struct {
	mu              sync.Mutex
	entries         map[modelTrafficKey]*modelTrafficState
	scopeEpoch      uint64
	appliedRevision uint64
	_               [32]byte
}

type globalTrafficBuckets struct {
	mu              sync.Mutex
	scopeEpoch      uint64
	appliedRevision uint64
	hasRPM          bool
	rpmBucket       tokenBucketState
	hasRPS          bool
	rpsBucket       tokenBucketState
}

type globalIPRateConfig struct {
	rpm           int
	burst         int
	rps           int
	rpsBurst      int
	maxConcurrent int
}

func (c globalIPRateConfig) isZero() bool {
	return c.rpm <= 0 && c.rps <= 0 && c.maxConcurrent <= 0
}

type globalIPEntry struct {
	ip        string
	inFlight  atomic.Int64
	hasRPM    bool
	rpmBucket tokenBucketState
	hasRPS    bool
	rpsBucket tokenBucketState
	lastUsed  time.Time
	prev      *globalIPEntry
	next      *globalIPEntry
}

type globalIPLimiter struct {
	mu                  sync.Mutex
	entries             map[string]*globalIPEntry
	head                *globalIPEntry
	tail                *globalIPEntry
	maxSize             int
	tracked             *atomic.Int64
	rejectedRateLimit   *atomic.Uint64
	rejectedConcurrency *atomic.Uint64
	rejectedCapacity    *atomic.Uint64
	queue               *requestQueue
	scopeEpoch          atomic.Uint64
	appliedRevision     atomic.Uint64
}

func newGlobalIPLimiter(
	maxSize int,
	tracked *atomic.Int64,
	rejectedRate *atomic.Uint64,
	rejectedConc *atomic.Uint64,
	rejectedCap *atomic.Uint64,
	queue *requestQueue,
) *globalIPLimiter {
	if maxSize <= 0 {
		maxSize = maxGlobalIPLimiterBuckets
	}
	return &globalIPLimiter{
		entries:             make(map[string]*globalIPEntry),
		maxSize:             maxSize,
		tracked:             tracked,
		rejectedRateLimit:   rejectedRate,
		rejectedConcurrency: rejectedConc,
		rejectedCapacity:    rejectedCap,
		queue:               queue,
	}
}

func (l *globalIPLimiter) moveToFrontLocked(node *globalIPEntry) {
	if node == l.head {
		return
	}
	l.unlinkLocked(node)
	l.pushFrontLocked(node)
}

func (l *globalIPLimiter) pushFrontLocked(node *globalIPEntry) {
	node.prev = nil
	node.next = l.head
	if l.head != nil {
		l.head.prev = node
	} else {
		l.tail = node
	}
	l.head = node
}

func (l *globalIPLimiter) unlinkLocked(node *globalIPEntry) {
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

func (l *globalIPLimiter) removeLocked(node *globalIPEntry) {
	l.unlinkLocked(node)
	delete(l.entries, node.ip)
	if l.tracked != nil {
		l.tracked.Store(int64(len(l.entries)))
	}
}

func (e *globalIPEntry) isReclaimableAt(now time.Time) bool {
	return e.inFlight.Load() == 0 &&
		(!e.hasRPM || e.rpmBucket.isFullAt(now)) &&
		(!e.hasRPS || e.rpsBucket.isFullAt(now))
}

func (l *globalIPLimiter) evictReclaimableFromTailLocked(now time.Time, stopWhenBelowCap bool) {
	for cur := l.tail; cur != nil; {
		prev := cur.prev
		if cur.isReclaimableAt(now) {
			l.removeLocked(cur)
			if stopWhenBelowCap && len(l.entries) < l.maxSize {
				return
			}
		}
		cur = prev
	}
}

func (l *globalIPLimiter) reconcileConfig(scopeEpoch uint64, cfg globalIPRateConfig, revision uint64, effectiveAt time.Time) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	curEpoch := l.scopeEpoch.Load()
	if scopeEpoch > 0 && curEpoch != scopeEpoch {
		l.entries = make(map[string]*globalIPEntry)
		l.head = nil
		l.tail = nil
		if l.tracked != nil {
			l.tracked.Store(0)
		}
		l.scopeEpoch.Store(scopeEpoch)
		l.appliedRevision.Store(0)
	}
	if revision > l.appliedRevision.Load() {
		l.appliedRevision.Store(revision)
	}
	if revision > 0 {
		for _, node := range l.entries {
			if cfg.rpm > 0 {
				if node.hasRPM {
					node.rpmBucket.transitionToRate(cfg.rpm, cfg.burst, false, revision, effectiveAt)
				}
			} else if node.hasRPM {
				if revision >= node.rpmBucket.appliedRevision {
					node.rpmBucket.settleTo(effectiveAt)
					if revision > node.rpmBucket.appliedRevision {
						node.rpmBucket.appliedRevision = revision
					}
					if node.rpmBucket.isFullAt(effectiveAt) {
						node.hasRPM = false
						node.rpmBucket = tokenBucketState{}
					}
				}
			}
			if cfg.rps > 0 {
				if node.hasRPS {
					node.rpsBucket.transitionToRate(cfg.rps, cfg.rpsBurst, true, revision, effectiveAt)
				}
			} else if node.hasRPS {
				if revision >= node.rpsBucket.appliedRevision {
					node.rpsBucket.settleTo(effectiveAt)
					if revision > node.rpsBucket.appliedRevision {
						node.rpsBucket.appliedRevision = revision
					}
					if node.rpsBucket.isFullAt(effectiveAt) {
						node.hasRPS = false
						node.rpsBucket = tokenBucketState{}
					}
				}
			}
			if !node.hasRPM && !node.hasRPS && node.inFlight.Load() == 0 {
				l.removeLocked(node)
			}
		}
	}
}

type ipInFlightLease struct {
	entry     *globalIPEntry
	queue     *requestQueue
	ipScope   string
	ipLimited bool
	once      sync.Once
}

func (l *ipInFlightLease) release() {
	if l == nil {
		return
	}
	l.once.Do(func() {
		if l.entry != nil {
			l.entry.inFlight.Add(-1)
		}
		if l.queue != nil && l.ipScope != "" && (l.ipLimited || l.queue.queuedNow.Load() > 0) {
			l.queue.wakeScope(l.ipScope)
		}
	})
}

func (l *globalIPLimiter) acquireSlots(
	ip string,
	cfg globalIPRateConfig,
	scopeEpoch uint64,
	snapshotRevision uint64,
	snapshotAppliedAt time.Time,
	now time.Time,
) trafficAcquireResult {
	return l.acquireWithMode(ip, cfg, scopeEpoch, snapshotRevision, snapshotAppliedAt, now, false, true)
}

func (l *globalIPLimiter) acquire(
	ip string,
	cfg globalIPRateConfig,
	scopeEpoch uint64,
	snapshotRevision uint64,
	snapshotAppliedAt time.Time,
	now time.Time,
) trafficAcquireResult {
	return l.acquireWithMode(ip, cfg, scopeEpoch, snapshotRevision, snapshotAppliedAt, now, true, false)
}

// Dynamic IP concurrency lifecycle: while all IP limits (IPRPM, IPRPS,
// IPMaxConcurrent) are zero, acquireWithMode allocates zero per-IP state
// (bounded-IP-state invariant). Dynamically enabling IPMaxConcurrent governs
// subsequent new admissions without preempting already-admitted in-flight HTTP
// or WebSocket requests; pre-activation in-flight requests drain cleanly via
// their existing release leases without leaking or underflowing counters.
func (l *globalIPLimiter) acquireWithMode(
	ip string,
	cfg globalIPRateConfig,
	scopeEpoch uint64,
	snapshotRevision uint64,
	snapshotAppliedAt time.Time,
	now time.Time,
	deductRate bool,
	deferConcurrencyCounter bool,
) trafficAcquireResult {
	if l == nil || cfg.isZero() {
		if l != nil {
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
		}
		return trafficAcquireResult{allowed: true}
	}
	if ip == "" {
		ip = "unknown"
	}

	l.mu.Lock()
	defer l.mu.Unlock()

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

	node := l.entries[ip]
	if node == nil && len(l.entries) >= l.maxSize {
		l.evictReclaimableFromTailLocked(now, true)
		if len(l.entries) >= l.maxSize {
			if l.rejectedCapacity != nil {
				l.rejectedCapacity.Add(1)
			}
			return trafficAcquireResult{
				allowed:    false,
				statusCode: http.StatusServiceUnavailable,
				errorCode:  "ip_limiter_capacity_exceeded",
				message:    "gateway per-IP limiter capacity exceeded",
			}
		}
	}

	if cfg.maxConcurrent > 0 && node != nil && node.inFlight.Load() >= int64(cfg.maxConcurrent) {
		var seq queueSeqSnapshot
		scope := queueScopeIP(ip)
		if l.queue != nil {
			seq = l.queue.captureSeq(scope)
		}
		if node.inFlight.Load() >= int64(cfg.maxConcurrent) {
			if !deferConcurrencyCounter && l.rejectedConcurrency != nil {
				l.rejectedConcurrency.Add(1)
			}
			return trafficAcquireResult{
				allowed:    false,
				statusCode: http.StatusTooManyRequests,
				errorCode:  "global_ip_concurrency_exceeded",
				message:    "client IP concurrency limit exceeded",
				queueable:  true,
				queueScope: scope,
				queueSeq:   seq,
			}
		}
	}

	effectiveAt := snapshotAppliedAt
	if effectiveAt.IsZero() {
		effectiveAt = now
	}

	var nextRPM tokenBucketState
	hasRPM := false
	if cfg.rpm > 0 {
		hasRPM = true
		if node != nil && node.hasRPM {
			nextRPM = node.rpmBucket
			nextRPM.transitionToRate(cfg.rpm, cfg.burst, false, snapshotRevision, effectiveAt)
			nextRPM.settleTo(now)
		} else {
			nextRPM.initRate(cfg.rpm, cfg.burst, false, snapshotRevision, now)
		}
		if nextRPM.tokens < 1.0 {
			if l.rejectedRateLimit != nil {
				l.rejectedRateLimit.Add(1)
			}
			return trafficAcquireResult{
				allowed:           false,
				statusCode:        http.StatusTooManyRequests,
				errorCode:         "global_ip_rate_limited",
				message:           "client IP rate limit exceeded",
				retryAfterSeconds: retryAfterSecondsForRate(1.0-nextRPM.tokens, nextRPM.rpm, false),
			}
		}
		nextRPM.tokens -= 1.0
	} else if node != nil && node.hasRPM {
		nextRPM = node.rpmBucket
		hasRPM = true
	}

	var nextRPS tokenBucketState
	hasRPS := false
	if cfg.rps > 0 {
		hasRPS = true
		if node != nil && node.hasRPS {
			nextRPS = node.rpsBucket
			nextRPS.transitionToRate(cfg.rps, cfg.rpsBurst, true, snapshotRevision, effectiveAt)
			nextRPS.settleTo(now)
		} else {
			nextRPS.initRate(cfg.rps, cfg.rpsBurst, true, snapshotRevision, now)
		}
		if nextRPS.tokens < 1.0 {
			if l.rejectedRateLimit != nil {
				l.rejectedRateLimit.Add(1)
			}
			return trafficAcquireResult{
				allowed:           false,
				statusCode:        http.StatusTooManyRequests,
				errorCode:         "global_ip_rate_limited",
				message:           "client IP rate limit exceeded",
				retryAfterSeconds: retryAfterSecondsForRate(1.0-nextRPS.tokens, nextRPS.rpm, true),
			}
		}
		nextRPS.tokens -= 1.0
	} else if node != nil && node.hasRPS {
		nextRPS = node.rpsBucket
		hasRPS = true
	}

	if !deductRate && cfg.maxConcurrent <= 0 {
		if node != nil {
			node.inFlight.Add(1)
			lease := &ipInFlightLease{entry: node, queue: l.queue, ipScope: queueScopeIP(ip)}
			return trafficAcquireResult{
				allowed: true,
				release: lease.release,
			}
		}
		return trafficAcquireResult{allowed: true}
	}
	if node == nil {
		node = &globalIPEntry{
			ip:       ip,
			lastUsed: now,
		}
		l.entries[ip] = node
		l.pushFrontLocked(node)
		if l.tracked != nil {
			l.tracked.Store(int64(len(l.entries)))
		}
	} else {
		if now.After(node.lastUsed) {
			node.lastUsed = now
		}
		l.moveToFrontLocked(node)
	}
	if deductRate {
		node.hasRPM = hasRPM
		node.rpmBucket = nextRPM
		node.hasRPS = hasRPS
		node.rpsBucket = nextRPS
	}
	node.inFlight.Add(1)
	lease := &ipInFlightLease{
		entry:     node,
		queue:     l.queue,
		ipScope:   queueScopeIP(ip),
		ipLimited: cfg.maxConcurrent > 0,
	}
	return trafficAcquireResult{
		allowed: true,
		release: lease.release,
	}
}

func (l *globalIPLimiter) sweepExpired(now time.Time) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.evictReclaimableFromTailLocked(now, false)
	l.mu.Unlock()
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
	limiter       *trafficLimiter
	state         *keyTrafficState
	modelState    *modelTrafficState
	keyScope      string
	modelScope    string
	keyLimited    bool
	modelLimited  bool
	globalLimited bool
	isWS          bool
	once          sync.Once
}

func (l *inFlightLease) release() {
	if l == nil {
		return
	}
	l.once.Do(func() {
		if l.modelState != nil {
			l.modelState.inFlight.Add(-1)
		}
		if l.state != nil {
			if l.isWS {
				l.state.wsConns.Add(-1)
			}
			l.state.inFlight.Add(-1)
		}
		if l.isWS {
			l.limiter.activeWSConnections.Add(-1)
		}
		l.limiter.activeInFlight.Add(-1)
		if l.limiter != nil && l.limiter.queue != nil {
			hasQueued := l.limiter.queue.queuedNow.Load() > 0
			if l.modelScope != "" && (l.modelLimited || hasQueued) {
				l.limiter.queue.wakeScope(l.modelScope)
			}
			if l.keyScope != "" && (l.keyLimited || hasQueued) {
				l.limiter.queue.wakeScope(l.keyScope)
			}
			if l.globalLimited || hasQueued {
				l.limiter.queue.wakeScope(queueScopeGlobal)
			}
		}
	})
}

type trafficLimiter struct {
	activeInFlight      atomic.Int64
	activeWSConnections atomic.Int64
	_                   [48]byte

	rejectedRateLimit      atomic.Uint64
	rejectedConcurrency    atomic.Uint64
	rejectedBodyTooLarge   atomic.Uint64
	rejectedInvalidKeyRate atomic.Uint64
	rejectedCapacity       atomic.Uint64
	rejectedWSConnections  atomic.Uint64
	trackedKeys            atomic.Int64
	trackedInvalidIPs      atomic.Int64
	trackedClientIPs       atomic.Int64

	lastSweepUnixNano    atomic.Int64
	scopeEpoch           atomic.Uint64
	appliedRevision      atomic.Uint64
	hasGlobalRateBuckets atomic.Bool
	maxKeysPerShard      int
	maxModelsPerShard    int

	globalBuckets globalTrafficBuckets
	shards        [trafficLimiterShards]keyTrafficShard
	modelShards   [trafficLimiterShards]modelTrafficShard
	invalidIPs    *invalidKeyLimiter
	globalIPs     *globalIPLimiter
	queue         *requestQueue
	ipBan         *ipBanTracker
}

func newTrafficLimiter() *trafficLimiter {
	return newTrafficLimiterWithCap(maxTrackedKeysPerShard)
}

func newTrafficLimiterWithCap(maxKeysPerShard int) *trafficLimiter {
	if maxKeysPerShard <= 0 {
		maxKeysPerShard = maxTrackedKeysPerShard
	}
	q := newRequestQueue()
	l := &trafficLimiter{
		maxKeysPerShard:   maxKeysPerShard,
		maxModelsPerShard: maxTrackedModelsPerShard,
		queue:             q,
		ipBan:             newIPBanTracker(),
	}
	for i := range l.shards {
		l.shards[i].entries = make(map[string]*keyTrafficState)
	}
	for i := range l.modelShards {
		l.modelShards[i].entries = make(map[modelTrafficKey]*modelTrafficState)
	}
	l.invalidIPs = newInvalidKeyLimiter(maxInvalidKeyIPBuckets, &l.trackedInvalidIPs)
	l.globalIPs = newGlobalIPLimiter(
		maxGlobalIPLimiterBuckets,
		&l.trackedClientIPs,
		&l.rejectedRateLimit,
		&l.rejectedConcurrency,
		&l.rejectedCapacity,
		q,
	)
	return l
}

func (l *trafficLimiter) shardKeyCap() int {
	if l != nil && l.maxKeysPerShard > 0 {
		return l.maxKeysPerShard
	}
	return maxTrackedKeysPerShard
}

func (l *trafficLimiter) modelShardCap() int {
	if l != nil && l.maxModelsPerShard > 0 {
		return l.maxModelsPerShard
	}
	return maxTrackedModelsPerShard
}

func (l *trafficLimiter) shardFor(keyID string) *keyTrafficShard {
	var h uint64 = 14695981039346656037
	for i := range len(keyID) {
		h ^= uint64(keyID[i])
		h *= 1099511628211
	}
	return &l.shards[h&(trafficLimiterShards-1)]
}

func (l *trafficLimiter) modelShardFor(keyID, model string) *modelTrafficShard {
	var h uint64 = 14695981039346656037
	for i := range len(keyID) {
		h ^= uint64(keyID[i])
		h *= 1099511628211
	}
	h ^= 0
	h *= 1099511628211
	for i := range len(model) {
		h ^= uint64(model[i])
		h *= 1099511628211
	}
	return &l.modelShards[h&(trafficLimiterShards-1)]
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

func (l *trafficLimiter) tryAcquireGlobalWS(maxWS int) bool {
	if maxWS <= 0 {
		l.activeWSConnections.Add(1)
		return true
	}
	limit := int64(maxWS)
	for {
		cur := l.activeWSConnections.Load()
		if cur >= limit {
			return false
		}
		if l.activeWSConnections.CompareAndSwap(cur, cur+1) {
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
	requestedModel    string
	queueable         bool
	queueScope        string
	queueSeq          queueSeqSnapshot
	release           func()
}

type jointTrafficParams struct {
	keyID                       string
	clientIP                    string
	canonicalModel              string
	isWebSocket                 bool
	globalLimits                GlobalTrafficLimits
	keyTraffic                  *KeyTrafficLimits
	modelSpec                   *ModelTrafficSpec
	scopeEpoch                  uint64
	snapshotRevision            uint64
	snapshotAppliedAt           time.Time
	now                         time.Time
	deferConcurrencyRejectCount bool
}

type committedRateTokens struct {
	scopeEpoch uint64
	globalRPM  bool
	globalRPS  bool
	ip         string
	ipRPM      bool
	ipRPS      bool
	keyID      string
	keyRPM     bool
	keyRPS     bool
	model      string
	modelRPM   bool
	modelRPS   bool
}

func (l *trafficLimiter) acquire(
	keyID string,
	globalMaxConcurrent int,
	keyTraffic *KeyTrafficLimits,
	scopeEpoch uint64,
	snapshotRevision uint64,
	snapshotAppliedAt time.Time,
	now time.Time,
) trafficAcquireResult {
	return l.acquireJoint(jointTrafficParams{
		keyID:             keyID,
		globalLimits:      GlobalTrafficLimits{MaxConcurrentRequests: globalMaxConcurrent},
		keyTraffic:        keyTraffic,
		scopeEpoch:        scopeEpoch,
		snapshotRevision:  snapshotRevision,
		snapshotAppliedAt: snapshotAppliedAt,
		now:               now,
	})
}

// acquireJoint performs an all-or-nothing check across Global (RPM/RPS/Concurrency/WS),
// Key (RPM/RPS/Concurrency/WS), and Per-Model (RPM/RPS/Concurrency) limits before
// committing any token consumption or concurrency/WS slot reservations.
func (l *trafficLimiter) acquireJoint(p jointTrafficParams) trafficAcquireResult {
	slots := l.acquireTrafficSlots(p)
	if !slots.allowed {
		return slots
	}
	_, rateRes := l.commitRateBuckets(p)
	if !rateRes.allowed {
		if slots.release != nil {
			slots.release()
		}
		return rateRes
	}
	return trafficAcquireResult{
		allowed: true,
		release: slots.release,
	}
}

// acquireTrafficSlots checks and reserves concurrency and WebSocket connection slots
// across Key, Per-Model, and Global limits without deducting any RPM/RPS tokens.
//
// Dynamic concurrency activation lifecycle: enabling Global/IP MaxConcurrent or
// per-model ModelLimits[].MaxConcurrent at runtime governs subsequent new
// admissions without preempting already-admitted in-flight HTTP or WebSocket
// requests. Requests admitted before activation drain cleanly via their
// idempotent release leases without negative counters or slot leaks, while
// preserving bounded IP allocation and zero unnecessary body parsing when no
// model-scoped rule or limit was active at admission time.
func (l *trafficLimiter) acquireTrafficSlots(p jointTrafficParams) trafficAcquireResult {
	keyID := p.keyID
	globalLimits := p.globalLimits
	keyTraffic := p.keyTraffic
	modelSpec := p.modelSpec
	canonicalModel := p.canonicalModel
	if modelSpec == nil || keyID == "" || canonicalModel == "" {
		modelSpec = nil
	}

	var keyMaxConcurrent, keyMaxWS int
	var policyRev int64
	var concRuleID, wsRuleID string
	if keyTraffic != nil {
		keyMaxConcurrent = keyTraffic.MaxConcurrent
		keyMaxWS = keyTraffic.MaxWSConnections
		policyRev = keyTraffic.PolicyRevision
		concRuleID = keyTraffic.ConcurrencyRuleID
		wsRuleID = keyTraffic.WSConnectionsRuleID
	}

	if p.scopeEpoch > 0 {
		if curEpoch := l.scopeEpoch.Load(); curEpoch > 0 && p.scopeEpoch != curEpoch {
			return trafficAcquireResult{
				allowed:    false,
				statusCode: http.StatusServiceUnavailable,
				errorCode:  "policy_generation_mismatch",
				message:    "governance policy snapshot generation mismatch",
			}
		}
	}
	if p.snapshotRevision > 0 {
		if curRev := l.appliedRevision.Load(); curRev > 0 && p.snapshotRevision < curRev {
			return trafficAcquireResult{
				allowed:       false,
				staleRevision: true,
				statusCode:    http.StatusServiceUnavailable,
				errorCode:     "policy_snapshot_stale",
				message:       "governance policy snapshot superseded",
			}
		}
	}

	// Lock ordering invariant: keyShard.mu -> modelShard.mu.
	var shard *keyTrafficShard
	var mShard *modelTrafficShard
	unlockAll := func() {
		if mShard != nil {
			mShard.mu.Unlock()
		}
		if shard != nil {
			shard.mu.Unlock()
		}
	}

	var st *keyTrafficState
	if keyID != "" {
		shard = l.shardFor(keyID)
		shard.mu.Lock()
		if p.scopeEpoch > 0 && shard.scopeEpoch > 0 && p.scopeEpoch != shard.scopeEpoch {
			unlockAll()
			return trafficAcquireResult{
				allowed:    false,
				statusCode: http.StatusServiceUnavailable,
				errorCode:  "policy_generation_mismatch",
				message:    "governance policy snapshot generation mismatch",
			}
		}
		if p.snapshotRevision > 0 && shard.appliedRevision > 0 && p.snapshotRevision < shard.appliedRevision {
			unlockAll()
			return trafficAcquireResult{
				allowed:       false,
				staleRevision: true,
				statusCode:    http.StatusServiceUnavailable,
				errorCode:     "policy_snapshot_stale",
				message:       "governance policy snapshot superseded",
			}
		}
		st = shard.entries[keyID]
		if keyMaxConcurrent > 0 && st != nil && st.inFlight.Load() >= int64(keyMaxConcurrent) {
			scope := queueScopeKey(keyID)
			var seq queueSeqSnapshot
			if !p.isWebSocket && l.queue != nil {
				seq = l.queue.captureSeq(scope)
			}
			if st.inFlight.Load() >= int64(keyMaxConcurrent) {
				unlockAll()
				if !p.deferConcurrencyRejectCount {
					l.rejectedConcurrency.Add(1)
				}
				return trafficAcquireResult{
					allowed:        false,
					statusCode:     http.StatusTooManyRequests,
					errorCode:      "concurrency_limit_exceeded",
					message:        "API key concurrency limit exceeded",
					ruleID:         concRuleID,
					policyRevision: policyRev,
					queueable:      !p.isWebSocket,
					queueScope:     scope,
					queueSeq:       seq,
				}
			}
		}
		if p.isWebSocket && keyMaxWS > 0 && st != nil && st.wsConns.Load() >= int64(keyMaxWS) {
			unlockAll()
			l.rejectedWSConnections.Add(1)
			return trafficAcquireResult{
				allowed:        false,
				statusCode:     http.StatusTooManyRequests,
				errorCode:      "ws_connection_limit_exceeded",
				message:        "API key WebSocket connection limit exceeded",
				ruleID:         wsRuleID,
				policyRevision: policyRev,
			}
		}
		if st == nil && !l.ensureShardCapacityLocked(shard, p.now) {
			unlockAll()
			l.rejectedCapacity.Add(1)
			return trafficAcquireResult{
				allowed:    false,
				statusCode: http.StatusServiceUnavailable,
				errorCode:  "traffic_limiter_capacity_exceeded",
				message:    "gateway traffic limiter capacity exceeded",
			}
		}
	}

	var mst *modelTrafficState
	var mKey modelTrafficKey
	if modelSpec != nil {
		mKey = modelTrafficKey{keyID: keyID, model: canonicalModel}
		mShard = l.modelShardFor(keyID, canonicalModel)
		mShard.mu.Lock()
		if p.scopeEpoch > 0 && mShard.scopeEpoch > 0 && p.scopeEpoch != mShard.scopeEpoch {
			unlockAll()
			return trafficAcquireResult{
				allowed:    false,
				statusCode: http.StatusServiceUnavailable,
				errorCode:  "policy_generation_mismatch",
				message:    "governance policy snapshot generation mismatch",
			}
		}
		if p.snapshotRevision > 0 && mShard.appliedRevision > 0 && p.snapshotRevision < mShard.appliedRevision {
			unlockAll()
			return trafficAcquireResult{
				allowed:       false,
				staleRevision: true,
				statusCode:    http.StatusServiceUnavailable,
				errorCode:     "policy_snapshot_stale",
				message:       "governance policy snapshot superseded",
			}
		}
		mst = mShard.entries[mKey]
		if modelSpec.MaxConcurrent > 0 && mst != nil && mst.inFlight.Load() >= int64(modelSpec.MaxConcurrent) {
			scope := queueScopeModel(keyID, canonicalModel)
			var seq queueSeqSnapshot
			if !p.isWebSocket && l.queue != nil {
				seq = l.queue.captureSeq(scope)
			}
			if mst.inFlight.Load() >= int64(modelSpec.MaxConcurrent) {
				unlockAll()
				if !p.deferConcurrencyRejectCount {
					l.rejectedConcurrency.Add(1)
				}
				return trafficAcquireResult{
					allowed:        false,
					statusCode:     http.StatusTooManyRequests,
					errorCode:      "model_concurrency_exceeded",
					message:        "per-model concurrency limit exceeded",
					ruleID:         modelSpec.RuleID,
					policyRevision: policyRev,
					requestedModel: canonicalModel,
					queueable:      !p.isWebSocket,
					queueScope:     scope,
					queueSeq:       seq,
				}
			}
		}
		if mst == nil && !l.ensureModelShardCapacityLocked(mShard, p.now) {
			unlockAll()
			l.rejectedCapacity.Add(1)
			return trafficAcquireResult{
				allowed:    false,
				statusCode: http.StatusServiceUnavailable,
				errorCode:  "traffic_limiter_capacity_exceeded",
				message:    "gateway per-model traffic limiter capacity exceeded",
			}
		}
	}

	var globalSeq queueSeqSnapshot
	if !p.isWebSocket && globalLimits.MaxConcurrentRequests > 0 && l.queue != nil {
		globalSeq = l.queue.captureSeq(queueScopeGlobal)
	}
	if !l.tryAcquireGlobal(globalLimits.MaxConcurrentRequests) {
		unlockAll()
		if !p.deferConcurrencyRejectCount {
			l.rejectedConcurrency.Add(1)
		}
		return trafficAcquireResult{
			allowed:    false,
			statusCode: http.StatusServiceUnavailable,
			errorCode:  "global_concurrency_limit_exceeded",
			message:    "gateway global concurrency limit exceeded",
			queueable:  !p.isWebSocket,
			queueScope: queueScopeGlobal,
			queueSeq:   globalSeq,
		}
	}
	if p.isWebSocket && !l.tryAcquireGlobalWS(globalLimits.MaxWSConnections) {
		l.activeInFlight.Add(-1)
		unlockAll()
		l.rejectedWSConnections.Add(1)
		return trafficAcquireResult{
			allowed:    false,
			statusCode: http.StatusTooManyRequests,
			errorCode:  "ws_connection_limit_exceeded",
			message:    "gateway WebSocket connection limit exceeded",
		}
	}

	if keyID != "" {
		if st == nil {
			st = &keyTrafficState{lastUsed: p.now}
			shard.entries[keyID] = st
			l.trackedKeys.Add(1)
		}
		st.inFlight.Add(1)
		if p.isWebSocket {
			st.wsConns.Add(1)
		}
		if p.now.After(st.lastUsed) {
			st.lastUsed = p.now
		}
	}
	if modelSpec != nil {
		if mst == nil {
			mst = &modelTrafficState{lastUsed: p.now}
			mShard.entries[mKey] = mst
		}
		mst.inFlight.Add(1)
		if p.now.After(mst.lastUsed) {
			mst.lastUsed = p.now
		}
	}

	unlockAll()

	var keyScope, modelScope string
	if st != nil {
		keyScope = queueScopeKey(keyID)
	}
	if mst != nil {
		modelScope = queueScopeModel(keyID, canonicalModel)
	}
	lease := &inFlightLease{
		limiter:       l,
		state:         st,
		modelState:    mst,
		keyScope:      keyScope,
		modelScope:    modelScope,
		keyLimited:    st != nil && keyTraffic != nil && keyTraffic.MaxConcurrent > 0,
		modelLimited:  mst != nil && modelSpec != nil && modelSpec.MaxConcurrent > 0,
		globalLimited: globalLimits.MaxConcurrentRequests > 0,
		isWS:          p.isWebSocket,
	}
	return trafficAcquireResult{
		allowed: true,
		release: lease.release,
	}
}

// commitRateBuckets performs an all-or-nothing check and deduction across Global, Per-IP,
// Key, and Per-Model RPM/RPS buckets before mutating any bucket.
func (l *trafficLimiter) commitRateBuckets(p jointTrafficParams) (committedRateTokens, trafficAcquireResult) {
	keyID := p.keyID
	globalLimits := p.globalLimits
	keyTraffic := p.keyTraffic
	modelSpec := p.modelSpec
	canonicalModel := p.canonicalModel
	if modelSpec == nil || keyID == "" || canonicalModel == "" {
		modelSpec = nil
	}

	var keyRPM, keyBurst, keyRPS, keyRPSBurst int
	var policyRev int64
	var rpmRuleID, rpsRuleID string
	if keyTraffic != nil {
		keyRPM = keyTraffic.RPM
		keyBurst = keyTraffic.Burst
		keyRPS = keyTraffic.RPS
		keyRPSBurst = keyTraffic.RPSBurst
		policyRev = keyTraffic.PolicyRevision
		rpmRuleID = keyTraffic.RPMRuleID
		rpsRuleID = keyTraffic.RPSRuleID
	}
	ipCfg := globalIPRateConfig{
		rpm:      globalLimits.IPRPM,
		burst:    globalLimits.IPBurst,
		rps:      globalLimits.IPRPS,
		rpsBurst: globalLimits.IPRPSBurst,
	}
	ip := p.clientIP
	if ip == "" {
		ip = "unknown"
	}

	effectiveAt := p.snapshotAppliedAt
	if effectiveAt.IsZero() {
		effectiveAt = p.now
	}

	// Fixed lock order: globalBuckets.mu -> globalIPs.mu -> keyShard.mu -> modelShard.mu.
	lockGlobal := globalLimits.GlobalRPM > 0 || globalLimits.GlobalRPS > 0 || l.hasGlobalRateBuckets.Load()
	lockIP := l.globalIPs != nil && (ipCfg.rpm > 0 || ipCfg.rps > 0)
	var shard *keyTrafficShard
	var mShard *modelTrafficShard

	unlockAll := func() {
		if mShard != nil {
			mShard.mu.Unlock()
		}
		if shard != nil {
			shard.mu.Unlock()
		}
		if lockIP {
			l.globalIPs.mu.Unlock()
		}
		if lockGlobal {
			l.globalBuckets.mu.Unlock()
		}
	}

	if lockGlobal {
		l.globalBuckets.mu.Lock()
		if p.scopeEpoch > 0 && l.globalBuckets.scopeEpoch > 0 && p.scopeEpoch != l.globalBuckets.scopeEpoch {
			unlockAll()
			return committedRateTokens{}, trafficAcquireResult{
				allowed:    false,
				statusCode: http.StatusServiceUnavailable,
				errorCode:  "policy_generation_mismatch",
				message:    "governance policy snapshot generation mismatch",
			}
		}
		if p.snapshotRevision > 0 && l.globalBuckets.appliedRevision > 0 && p.snapshotRevision < l.globalBuckets.appliedRevision {
			unlockAll()
			return committedRateTokens{}, trafficAcquireResult{
				allowed:       false,
				staleRevision: true,
				statusCode:    http.StatusServiceUnavailable,
				errorCode:     "policy_snapshot_stale",
				message:       "governance policy snapshot superseded",
			}
		}
	} else {
		if p.scopeEpoch > 0 {
			if curEpoch := l.scopeEpoch.Load(); curEpoch > 0 && p.scopeEpoch != curEpoch {
				return committedRateTokens{}, trafficAcquireResult{
					allowed:    false,
					statusCode: http.StatusServiceUnavailable,
					errorCode:  "policy_generation_mismatch",
					message:    "governance policy snapshot generation mismatch",
				}
			}
		}
		if p.snapshotRevision > 0 {
			if curRev := l.appliedRevision.Load(); curRev > 0 && p.snapshotRevision < curRev {
				return committedRateTokens{}, trafficAcquireResult{
					allowed:       false,
					staleRevision: true,
					statusCode:    http.StatusServiceUnavailable,
					errorCode:     "policy_snapshot_stale",
					message:       "governance policy snapshot superseded",
				}
			}
		}
	}

	var ipNode *globalIPEntry
	if lockIP {
		l.globalIPs.mu.Lock()
		if p.scopeEpoch > 0 {
			if curEpoch := l.globalIPs.scopeEpoch.Load(); curEpoch > 0 && p.scopeEpoch != curEpoch {
				unlockAll()
				return committedRateTokens{}, trafficAcquireResult{
					allowed:    false,
					statusCode: http.StatusServiceUnavailable,
					errorCode:  "policy_generation_mismatch",
					message:    "governance policy snapshot generation mismatch",
				}
			}
		}
		if p.snapshotRevision > 0 {
			if curRev := l.globalIPs.appliedRevision.Load(); curRev > 0 && p.snapshotRevision < curRev {
				unlockAll()
				return committedRateTokens{}, trafficAcquireResult{
					allowed:       false,
					staleRevision: true,
					statusCode:    http.StatusServiceUnavailable,
					errorCode:     "policy_snapshot_stale",
					message:       "governance policy snapshot superseded",
				}
			}
		}
		ipNode = l.globalIPs.entries[ip]
		if ipNode == nil && len(l.globalIPs.entries) >= l.globalIPs.maxSize {
			l.globalIPs.evictReclaimableFromTailLocked(p.now, true)
			if len(l.globalIPs.entries) >= l.globalIPs.maxSize {
				unlockAll()
				l.rejectedCapacity.Add(1)
				return committedRateTokens{}, trafficAcquireResult{
					allowed:    false,
					statusCode: http.StatusServiceUnavailable,
					errorCode:  "ip_limiter_capacity_exceeded",
					message:    "gateway per-IP limiter capacity exceeded",
				}
			}
		}
	}

	var st *keyTrafficState
	if keyID != "" {
		shard = l.shardFor(keyID)
		shard.mu.Lock()
		if p.scopeEpoch > 0 && shard.scopeEpoch > 0 && p.scopeEpoch != shard.scopeEpoch {
			unlockAll()
			return committedRateTokens{}, trafficAcquireResult{
				allowed:    false,
				statusCode: http.StatusServiceUnavailable,
				errorCode:  "policy_generation_mismatch",
				message:    "governance policy snapshot generation mismatch",
			}
		}
		if p.snapshotRevision > 0 && shard.appliedRevision > 0 && p.snapshotRevision < shard.appliedRevision {
			unlockAll()
			return committedRateTokens{}, trafficAcquireResult{
				allowed:       false,
				staleRevision: true,
				statusCode:    http.StatusServiceUnavailable,
				errorCode:     "policy_snapshot_stale",
				message:       "governance policy snapshot superseded",
			}
		}
		st = shard.entries[keyID]
		if st == nil && (keyRPM > 0 || keyRPS > 0) && !l.ensureShardCapacityLocked(shard, p.now) {
			unlockAll()
			l.rejectedCapacity.Add(1)
			return committedRateTokens{}, trafficAcquireResult{
				allowed:    false,
				statusCode: http.StatusServiceUnavailable,
				errorCode:  "traffic_limiter_capacity_exceeded",
				message:    "gateway traffic limiter capacity exceeded",
			}
		}
	}

	var mst *modelTrafficState
	var mKey modelTrafficKey
	if modelSpec != nil {
		mKey = modelTrafficKey{keyID: keyID, model: canonicalModel}
		mShard = l.modelShardFor(keyID, canonicalModel)
		mShard.mu.Lock()
		if p.scopeEpoch > 0 && mShard.scopeEpoch > 0 && p.scopeEpoch != mShard.scopeEpoch {
			unlockAll()
			return committedRateTokens{}, trafficAcquireResult{
				allowed:    false,
				statusCode: http.StatusServiceUnavailable,
				errorCode:  "policy_generation_mismatch",
				message:    "governance policy snapshot generation mismatch",
			}
		}
		if p.snapshotRevision > 0 && mShard.appliedRevision > 0 && p.snapshotRevision < mShard.appliedRevision {
			unlockAll()
			return committedRateTokens{}, trafficAcquireResult{
				allowed:       false,
				staleRevision: true,
				statusCode:    http.StatusServiceUnavailable,
				errorCode:     "policy_snapshot_stale",
				message:       "governance policy snapshot superseded",
			}
		}
		mst = mShard.entries[mKey]
		if mst == nil && (modelSpec.RPM > 0 || modelSpec.RPS > 0) && !l.ensureModelShardCapacityLocked(mShard, p.now) {
			unlockAll()
			l.rejectedCapacity.Add(1)
			return committedRateTokens{}, trafficAcquireResult{
				allowed:    false,
				statusCode: http.StatusServiceUnavailable,
				errorCode:  "traffic_limiter_capacity_exceeded",
				message:    "gateway per-model traffic limiter capacity exceeded",
			}
		}
	}

	// Check ALL token buckets on stack copies BEFORE mutating any state.
	var nextGlobalRPM, nextGlobalRPS tokenBucketState
	hasGlobalRPM := lockGlobal && l.globalBuckets.hasRPM
	if hasGlobalRPM {
		nextGlobalRPM = l.globalBuckets.rpmBucket
	}
	deductGlobalRPM := false
	if globalLimits.GlobalRPM > 0 {
		if !hasGlobalRPM {
			nextGlobalRPM.initRate(globalLimits.GlobalRPM, globalLimits.GlobalBurst, false, p.snapshotRevision, p.now)
			hasGlobalRPM = true
		} else {
			nextGlobalRPM.transitionToRate(globalLimits.GlobalRPM, globalLimits.GlobalBurst, false, p.snapshotRevision, effectiveAt)
			nextGlobalRPM.settleTo(p.now)
		}
		if nextGlobalRPM.tokens < 1.0 {
			retryAfter := retryAfterSecondsForRate(1.0-nextGlobalRPM.tokens, nextGlobalRPM.rpm, false)
			unlockAll()
			l.rejectedRateLimit.Add(1)
			return committedRateTokens{}, trafficAcquireResult{
				allowed:           false,
				statusCode:        http.StatusTooManyRequests,
				errorCode:         "global_rate_limit_exceeded",
				message:           "gateway global rate limit exceeded",
				retryAfterSeconds: retryAfter,
			}
		}
		nextGlobalRPM.tokens -= 1.0
		deductGlobalRPM = true
	}

	hasGlobalRPS := lockGlobal && l.globalBuckets.hasRPS
	if hasGlobalRPS {
		nextGlobalRPS = l.globalBuckets.rpsBucket
	}
	deductGlobalRPS := false
	if globalLimits.GlobalRPS > 0 {
		if !hasGlobalRPS {
			nextGlobalRPS.initRate(globalLimits.GlobalRPS, globalLimits.GlobalRPSBurst, true, p.snapshotRevision, p.now)
			hasGlobalRPS = true
		} else {
			nextGlobalRPS.transitionToRate(globalLimits.GlobalRPS, globalLimits.GlobalRPSBurst, true, p.snapshotRevision, effectiveAt)
			nextGlobalRPS.settleTo(p.now)
		}
		if nextGlobalRPS.tokens < 1.0 {
			retryAfter := retryAfterSecondsForRate(1.0-nextGlobalRPS.tokens, nextGlobalRPS.rpm, true)
			unlockAll()
			l.rejectedRateLimit.Add(1)
			return committedRateTokens{}, trafficAcquireResult{
				allowed:           false,
				statusCode:        http.StatusTooManyRequests,
				errorCode:         "global_rate_limit_exceeded",
				message:           "gateway global rate limit exceeded",
				retryAfterSeconds: retryAfter,
			}
		}
		nextGlobalRPS.tokens -= 1.0
		deductGlobalRPS = true
	}

	var nextIPRPM, nextIPRPS tokenBucketState
	hasIPRPM := lockIP && ipNode != nil && ipNode.hasRPM
	if hasIPRPM {
		nextIPRPM = ipNode.rpmBucket
	}
	deductIPRPM := false
	if lockIP && ipCfg.rpm > 0 {
		if !hasIPRPM {
			nextIPRPM.initRate(ipCfg.rpm, ipCfg.burst, false, p.snapshotRevision, p.now)
			hasIPRPM = true
		} else {
			nextIPRPM.transitionToRate(ipCfg.rpm, ipCfg.burst, false, p.snapshotRevision, effectiveAt)
			nextIPRPM.settleTo(p.now)
		}
		if nextIPRPM.tokens < 1.0 {
			retryAfter := retryAfterSecondsForRate(1.0-nextIPRPM.tokens, nextIPRPM.rpm, false)
			unlockAll()
			l.rejectedRateLimit.Add(1)
			return committedRateTokens{}, trafficAcquireResult{
				allowed:           false,
				statusCode:        http.StatusTooManyRequests,
				errorCode:         "global_ip_rate_limited",
				message:           "client IP rate limit exceeded",
				retryAfterSeconds: retryAfter,
			}
		}
		nextIPRPM.tokens -= 1.0
		deductIPRPM = true
	}

	hasIPRPS := lockIP && ipNode != nil && ipNode.hasRPS
	if hasIPRPS {
		nextIPRPS = ipNode.rpsBucket
	}
	deductIPRPS := false
	if lockIP && ipCfg.rps > 0 {
		if !hasIPRPS {
			nextIPRPS.initRate(ipCfg.rps, ipCfg.rpsBurst, true, p.snapshotRevision, p.now)
			hasIPRPS = true
		} else {
			nextIPRPS.transitionToRate(ipCfg.rps, ipCfg.rpsBurst, true, p.snapshotRevision, effectiveAt)
			nextIPRPS.settleTo(p.now)
		}
		if nextIPRPS.tokens < 1.0 {
			retryAfter := retryAfterSecondsForRate(1.0-nextIPRPS.tokens, nextIPRPS.rpm, true)
			unlockAll()
			l.rejectedRateLimit.Add(1)
			return committedRateTokens{}, trafficAcquireResult{
				allowed:           false,
				statusCode:        http.StatusTooManyRequests,
				errorCode:         "global_ip_rate_limited",
				message:           "client IP rate limit exceeded",
				retryAfterSeconds: retryAfter,
			}
		}
		nextIPRPS.tokens -= 1.0
		deductIPRPS = true
	}

	var nextKeyRPM, nextKeyRPS tokenBucketState
	hasKeyRPM := st != nil && st.hasRPM
	if hasKeyRPM {
		nextKeyRPM = st.bucket
	}
	deductKeyRPM := false
	if keyID != "" && keyRPM > 0 {
		if !hasKeyRPM {
			nextKeyRPM.initRate(keyRPM, keyBurst, false, p.snapshotRevision, p.now)
			hasKeyRPM = true
		} else {
			nextKeyRPM.transitionToRate(keyRPM, keyBurst, false, p.snapshotRevision, effectiveAt)
			nextKeyRPM.settleTo(p.now)
		}
		if nextKeyRPM.tokens < 1.0 {
			retryAfter := retryAfterSecondsForRate(1.0-nextKeyRPM.tokens, nextKeyRPM.rpm, false)
			unlockAll()
			l.rejectedRateLimit.Add(1)
			return committedRateTokens{}, trafficAcquireResult{
				allowed:           false,
				statusCode:        http.StatusTooManyRequests,
				errorCode:         "rate_limit_exceeded",
				message:           "API key rate limit exceeded",
				ruleID:            rpmRuleID,
				policyRevision:    policyRev,
				retryAfterSeconds: retryAfter,
			}
		}
		nextKeyRPM.tokens -= 1.0
		deductKeyRPM = true
	}

	hasKeyRPS := st != nil && st.hasRPS
	if hasKeyRPS {
		nextKeyRPS = st.rpsBucket
	}
	deductKeyRPS := false
	if keyID != "" && keyRPS > 0 {
		if !hasKeyRPS {
			nextKeyRPS.initRate(keyRPS, keyRPSBurst, true, p.snapshotRevision, p.now)
			hasKeyRPS = true
		} else {
			nextKeyRPS.transitionToRate(keyRPS, keyRPSBurst, true, p.snapshotRevision, effectiveAt)
			nextKeyRPS.settleTo(p.now)
		}
		if nextKeyRPS.tokens < 1.0 {
			retryAfter := retryAfterSecondsForRate(1.0-nextKeyRPS.tokens, nextKeyRPS.rpm, true)
			unlockAll()
			l.rejectedRateLimit.Add(1)
			return committedRateTokens{}, trafficAcquireResult{
				allowed:           false,
				statusCode:        http.StatusTooManyRequests,
				errorCode:         "rate_limit_exceeded",
				message:           "API key rate limit exceeded",
				ruleID:            rpsRuleID,
				policyRevision:    policyRev,
				retryAfterSeconds: retryAfter,
			}
		}
		nextKeyRPS.tokens -= 1.0
		deductKeyRPS = true
	}

	var nextModelRPM, nextModelRPS tokenBucketState
	hasModelRPM := mst != nil && mst.hasRPM
	if hasModelRPM {
		nextModelRPM = mst.rpmBucket
	}
	deductModelRPM := false
	if modelSpec != nil && modelSpec.RPM > 0 {
		if !hasModelRPM {
			nextModelRPM.initRate(modelSpec.RPM, modelSpec.Burst, false, p.snapshotRevision, p.now)
			hasModelRPM = true
		} else {
			nextModelRPM.transitionToRate(modelSpec.RPM, modelSpec.Burst, false, p.snapshotRevision, effectiveAt)
			nextModelRPM.settleTo(p.now)
		}
		if nextModelRPM.tokens < 1.0 {
			retryAfter := retryAfterSecondsForRate(1.0-nextModelRPM.tokens, nextModelRPM.rpm, false)
			unlockAll()
			l.rejectedRateLimit.Add(1)
			return committedRateTokens{}, trafficAcquireResult{
				allowed:           false,
				statusCode:        http.StatusTooManyRequests,
				errorCode:         "model_rate_limit_exceeded",
				message:           "per-model rate limit exceeded",
				ruleID:            modelSpec.RuleID,
				policyRevision:    policyRev,
				retryAfterSeconds: retryAfter,
				requestedModel:    canonicalModel,
			}
		}
		nextModelRPM.tokens -= 1.0
		deductModelRPM = true
	}

	hasModelRPS := mst != nil && mst.hasRPS
	if hasModelRPS {
		nextModelRPS = mst.rpsBucket
	}
	deductModelRPS := false
	if modelSpec != nil && modelSpec.RPS > 0 {
		if !hasModelRPS {
			nextModelRPS.initRate(modelSpec.RPS, modelSpec.RPSBurst, true, p.snapshotRevision, p.now)
			hasModelRPS = true
		} else {
			nextModelRPS.transitionToRate(modelSpec.RPS, modelSpec.RPSBurst, true, p.snapshotRevision, effectiveAt)
			nextModelRPS.settleTo(p.now)
		}
		if nextModelRPS.tokens < 1.0 {
			retryAfter := retryAfterSecondsForRate(1.0-nextModelRPS.tokens, nextModelRPS.rpm, true)
			unlockAll()
			l.rejectedRateLimit.Add(1)
			return committedRateTokens{}, trafficAcquireResult{
				allowed:           false,
				statusCode:        http.StatusTooManyRequests,
				errorCode:         "model_rate_limit_exceeded",
				message:           "per-model rate limit exceeded",
				ruleID:            modelSpec.RuleID,
				policyRevision:    policyRev,
				retryAfterSeconds: retryAfter,
				requestedModel:    canonicalModel,
			}
		}
		nextModelRPS.tokens -= 1.0
		deductModelRPS = true
	}

	// Commit point: every rate bucket passed; commit all mutations atomically.
	if lockGlobal {
		l.globalBuckets.hasRPM = hasGlobalRPM
		l.globalBuckets.rpmBucket = nextGlobalRPM
		l.globalBuckets.hasRPS = hasGlobalRPS
		l.globalBuckets.rpsBucket = nextGlobalRPS
		if hasGlobalRPM || hasGlobalRPS {
			l.hasGlobalRateBuckets.Store(true)
		}
	}
	if lockIP {
		if ipNode == nil {
			ipNode = &globalIPEntry{ip: ip, lastUsed: p.now}
			l.globalIPs.entries[ip] = ipNode
			l.globalIPs.pushFrontLocked(ipNode)
			if l.globalIPs.tracked != nil {
				l.globalIPs.tracked.Store(int64(len(l.globalIPs.entries)))
			}
		} else {
			if p.now.After(ipNode.lastUsed) {
				ipNode.lastUsed = p.now
			}
			l.globalIPs.moveToFrontLocked(ipNode)
		}
		ipNode.hasRPM = hasIPRPM
		ipNode.rpmBucket = nextIPRPM
		ipNode.hasRPS = hasIPRPS
		ipNode.rpsBucket = nextIPRPS
	}
	if keyID != "" && (st != nil || keyRPM > 0 || keyRPS > 0) {
		if st == nil {
			st = &keyTrafficState{lastUsed: p.now}
			shard.entries[keyID] = st
			l.trackedKeys.Add(1)
		}
		st.hasRPM = hasKeyRPM
		st.bucket = nextKeyRPM
		st.hasRPS = hasKeyRPS
		st.rpsBucket = nextKeyRPS
		if p.now.After(st.lastUsed) {
			st.lastUsed = p.now
		}
	}
	if modelSpec != nil && (mst != nil || modelSpec.RPM > 0 || modelSpec.RPS > 0) {
		if mst == nil {
			mst = &modelTrafficState{lastUsed: p.now}
			mShard.entries[mKey] = mst
		}
		mst.hasRPM = hasModelRPM
		mst.rpmBucket = nextModelRPM
		mst.hasRPS = hasModelRPS
		mst.rpsBucket = nextModelRPS
		if p.now.After(mst.lastUsed) {
			mst.lastUsed = p.now
		}
	}

	unlockAll()
	return committedRateTokens{
		scopeEpoch: p.scopeEpoch,
		globalRPM:  deductGlobalRPM,
		globalRPS:  deductGlobalRPS,
		ip:         ip,
		ipRPM:      deductIPRPM,
		ipRPS:      deductIPRPS,
		keyID:      keyID,
		keyRPM:     deductKeyRPM,
		keyRPS:     deductKeyRPS,
		model:      canonicalModel,
		modelRPM:   deductModelRPM,
		modelRPS:   deductModelRPS,
	}, trafficAcquireResult{allowed: true}
}

func refundBucketToken(b *tokenBucketState, now time.Time) {
	if b == nil || b.rpm <= 0 || b.capacity <= 0 {
		return
	}
	b.settleTo(now)
	b.tokens += 1.0
	if b.tokens > b.capacity {
		b.tokens = b.capacity
	}
}

func (l *trafficLimiter) refundRateBuckets(tok committedRateTokens, now time.Time) {
	if l == nil {
		return
	}
	if !tok.globalRPM && !tok.globalRPS && !tok.ipRPM && !tok.ipRPS && !tok.keyRPM && !tok.keyRPS && !tok.modelRPM && !tok.modelRPS {
		return
	}
	if tok.globalRPM || tok.globalRPS {
		l.globalBuckets.mu.Lock()
		if l.globalBuckets.scopeEpoch == 0 || tok.scopeEpoch == 0 || l.globalBuckets.scopeEpoch == tok.scopeEpoch {
			if tok.globalRPM && l.globalBuckets.hasRPM {
				refundBucketToken(&l.globalBuckets.rpmBucket, now)
			}
			if tok.globalRPS && l.globalBuckets.hasRPS {
				refundBucketToken(&l.globalBuckets.rpsBucket, now)
			}
		}
		l.globalBuckets.mu.Unlock()
	}
	if (tok.ipRPM || tok.ipRPS) && l.globalIPs != nil {
		l.globalIPs.mu.Lock()
		if curEpoch := l.globalIPs.scopeEpoch.Load(); tok.scopeEpoch == 0 || curEpoch == 0 || curEpoch == tok.scopeEpoch {
			if node := l.globalIPs.entries[tok.ip]; node != nil {
				if tok.ipRPM && node.hasRPM {
					refundBucketToken(&node.rpmBucket, now)
				}
				if tok.ipRPS && node.hasRPS {
					refundBucketToken(&node.rpsBucket, now)
				}
			}
		}
		l.globalIPs.mu.Unlock()
	}
	if (tok.keyRPM || tok.keyRPS) && tok.keyID != "" {
		shard := l.shardFor(tok.keyID)
		shard.mu.Lock()
		if tok.scopeEpoch == 0 || shard.scopeEpoch == 0 || shard.scopeEpoch == tok.scopeEpoch {
			if st := shard.entries[tok.keyID]; st != nil {
				if tok.keyRPM && st.hasRPM {
					refundBucketToken(&st.bucket, now)
				}
				if tok.keyRPS && st.hasRPS {
					refundBucketToken(&st.rpsBucket, now)
				}
			}
		}
		shard.mu.Unlock()
	}
	if (tok.modelRPM || tok.modelRPS) && tok.keyID != "" && tok.model != "" {
		mShard := l.modelShardFor(tok.keyID, tok.model)
		mShard.mu.Lock()
		if tok.scopeEpoch == 0 || mShard.scopeEpoch == 0 || mShard.scopeEpoch == tok.scopeEpoch {
			if mst := mShard.entries[modelTrafficKey{keyID: tok.keyID, model: tok.model}]; mst != nil {
				if tok.modelRPM && mst.hasRPM {
					refundBucketToken(&mst.rpmBucket, now)
				}
				if tok.modelRPS && mst.hasRPS {
					refundBucketToken(&mst.rpsBucket, now)
				}
			}
		}
		mShard.mu.Unlock()
	}
}

func (st *keyTrafficState) isReclaimableAt(now time.Time) bool {
	return st.inFlight.Load() == 0 &&
		st.wsConns.Load() == 0 &&
		(!st.hasRPM || st.bucket.isFullAt(now)) &&
		(!st.hasRPS || st.rpsBucket.isFullAt(now))
}

// ensureShardCapacityLocked enforces the hard per-shard key cardinality cap
// before admitting a new canonical KeyID. It only reclaims idle entries with
// zero active in-flight/WS requests whose rate buckets are absent or full.
func (l *trafficLimiter) ensureShardCapacityLocked(shard *keyTrafficShard, now time.Time) bool {
	capLimit := l.shardKeyCap()
	if len(shard.entries) < capLimit {
		return true
	}
	for k, st := range shard.entries {
		if st.isReclaimableAt(now) {
			delete(shard.entries, k)
			l.trackedKeys.Add(-1)
		}
	}
	return len(shard.entries) < capLimit
}

func (mst *modelTrafficState) isReclaimableAt(now time.Time) bool {
	return mst.inFlight.Load() == 0 &&
		(!mst.hasRPM || mst.rpmBucket.isFullAt(now)) &&
		(!mst.hasRPS || mst.rpsBucket.isFullAt(now))
}

func (l *trafficLimiter) ensureModelShardCapacityLocked(shard *modelTrafficShard, now time.Time) bool {
	capLimit := l.modelShardCap()
	if len(shard.entries) < capLimit {
		return true
	}
	for k, mst := range shard.entries {
		if mst.isReclaimableAt(now) {
			delete(shard.entries, k)
		}
	}
	return len(shard.entries) < capLimit
}

type keyRPMConfig struct {
	rpm      int
	burst    int
	rps      int
	rpsBurst int
}

type modelTrafficConfig struct {
	rpm      int
	burst    int
	rps      int
	rpsBurst int
}

func (l *trafficLimiter) reconcileGlobalTraffic(cfg GlobalTrafficLimits, scopeEpoch uint64, revision uint64, effectiveAt time.Time) {
	if l == nil {
		return
	}
	l.globalBuckets.mu.Lock()
	defer l.globalBuckets.mu.Unlock()

	if scopeEpoch > 0 && l.globalBuckets.scopeEpoch != scopeEpoch {
		l.globalBuckets.hasRPM = false
		l.globalBuckets.rpmBucket = tokenBucketState{}
		l.globalBuckets.hasRPS = false
		l.globalBuckets.rpsBucket = tokenBucketState{}
		l.globalBuckets.scopeEpoch = scopeEpoch
		l.globalBuckets.appliedRevision = 0
	}
	if revision > l.globalBuckets.appliedRevision {
		l.globalBuckets.appliedRevision = revision
	}
	if revision > 0 {
		if cfg.GlobalRPM > 0 {
			if l.globalBuckets.hasRPM {
				l.globalBuckets.rpmBucket.transitionToRate(cfg.GlobalRPM, cfg.GlobalBurst, false, revision, effectiveAt)
			}
		} else if l.globalBuckets.hasRPM {
			if revision >= l.globalBuckets.rpmBucket.appliedRevision {
				l.globalBuckets.rpmBucket.settleTo(effectiveAt)
				if revision > l.globalBuckets.rpmBucket.appliedRevision {
					l.globalBuckets.rpmBucket.appliedRevision = revision
				}
				if l.globalBuckets.rpmBucket.isFullAt(effectiveAt) {
					l.globalBuckets.hasRPM = false
					l.globalBuckets.rpmBucket = tokenBucketState{}
				}
			}
		}
		if cfg.GlobalRPS > 0 {
			if l.globalBuckets.hasRPS {
				l.globalBuckets.rpsBucket.transitionToRate(cfg.GlobalRPS, cfg.GlobalRPSBurst, true, revision, effectiveAt)
			}
		} else if l.globalBuckets.hasRPS {
			if revision >= l.globalBuckets.rpsBucket.appliedRevision {
				l.globalBuckets.rpsBucket.settleTo(effectiveAt)
				if revision > l.globalBuckets.rpsBucket.appliedRevision {
					l.globalBuckets.rpsBucket.appliedRevision = revision
				}
				if l.globalBuckets.rpsBucket.isFullAt(effectiveAt) {
					l.globalBuckets.hasRPS = false
					l.globalBuckets.rpsBucket = tokenBucketState{}
				}
			}
		}
	}
	l.hasGlobalRateBuckets.Store(l.globalBuckets.hasRPM || l.globalBuckets.hasRPS || cfg.GlobalRPM > 0 || cfg.GlobalRPS > 0)
}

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
				st.hasRPS = false
				st.rpsBucket = tokenBucketState{}
				if !keep {
					if st.inFlight.Load() == 0 && st.wsConns.Load() == 0 {
						delete(shard.entries, keyID)
						l.trackedKeys.Add(-1)
					}
					continue
				}
			}
			if cfg.rpm > 0 {
				if st.hasRPM {
					st.bucket.transitionToRate(cfg.rpm, cfg.burst, false, revision, effectiveAt)
				}
			} else if st.hasRPM {
				if revision <= 0 || revision >= st.bucket.appliedRevision {
					st.bucket.settleTo(effectiveAt)
					if revision > st.bucket.appliedRevision {
						st.bucket.appliedRevision = revision
					}
					if st.bucket.isFullAt(effectiveAt) {
						st.hasRPM = false
						st.bucket = tokenBucketState{}
					}
				}
			}
			if cfg.rps > 0 {
				if st.hasRPS {
					st.rpsBucket.transitionToRate(cfg.rps, cfg.rpsBurst, true, revision, effectiveAt)
				}
			} else if st.hasRPS {
				if revision <= 0 || revision >= st.rpsBucket.appliedRevision {
					st.rpsBucket.settleTo(effectiveAt)
					if revision > st.rpsBucket.appliedRevision {
						st.rpsBucket.appliedRevision = revision
					}
					if st.rpsBucket.isFullAt(effectiveAt) {
						st.hasRPS = false
						st.rpsBucket = tokenBucketState{}
					}
				}
			}
			if !st.hasRPM && !st.hasRPS && st.inFlight.Load() == 0 && st.wsConns.Load() == 0 {
				delete(shard.entries, keyID)
				l.trackedKeys.Add(-1)
			}
		}
		shard.mu.Unlock()
	}
}

func (l *trafficLimiter) reconcileModels(modelConfigs map[modelTrafficKey]modelTrafficConfig, scopeEpoch uint64, revision uint64, effectiveAt time.Time) {
	if l == nil {
		return
	}
	for i := range l.modelShards {
		shard := &l.modelShards[i]
		shard.mu.Lock()
		scopeChanged := scopeEpoch > 0 && shard.scopeEpoch != scopeEpoch
		if scopeChanged {
			shard.scopeEpoch = scopeEpoch
			shard.appliedRevision = 0
		}
		if revision > shard.appliedRevision {
			shard.appliedRevision = revision
		}
		for mKey, mst := range shard.entries {
			cfg, keep := modelConfigs[mKey]
			if !keep || scopeChanged {
				mst.hasRPM = false
				mst.rpmBucket = tokenBucketState{}
				mst.hasRPS = false
				mst.rpsBucket = tokenBucketState{}
				if !keep {
					if mst.inFlight.Load() == 0 {
						delete(shard.entries, mKey)
					}
					continue
				}
			}
			if cfg.rpm > 0 {
				if mst.hasRPM {
					mst.rpmBucket.transitionToRate(cfg.rpm, cfg.burst, false, revision, effectiveAt)
				}
			} else if mst.hasRPM {
				if revision <= 0 || revision >= mst.rpmBucket.appliedRevision {
					mst.rpmBucket.settleTo(effectiveAt)
					if revision > mst.rpmBucket.appliedRevision {
						mst.rpmBucket.appliedRevision = revision
					}
					if mst.rpmBucket.isFullAt(effectiveAt) {
						mst.hasRPM = false
						mst.rpmBucket = tokenBucketState{}
					}
				}
			}
			if cfg.rps > 0 {
				if mst.hasRPS {
					mst.rpsBucket.transitionToRate(cfg.rps, cfg.rpsBurst, true, revision, effectiveAt)
				}
			} else if mst.hasRPS {
				if revision <= 0 || revision >= mst.rpsBucket.appliedRevision {
					mst.rpsBucket.settleTo(effectiveAt)
					if revision > mst.rpsBucket.appliedRevision {
						mst.rpsBucket.appliedRevision = revision
					}
					if mst.rpsBucket.isFullAt(effectiveAt) {
						mst.hasRPS = false
						mst.rpsBucket = tokenBucketState{}
					}
				}
			}
			if !mst.hasRPM && !mst.hasRPS && mst.inFlight.Load() == 0 {
				delete(shard.entries, mKey)
			}
		}
		shard.mu.Unlock()
	}
}

// sweepIdle removes fully refilled idle key/model/IP buckets.
func (l *trafficLimiter) sweepIdle(now time.Time) {
	if l == nil {
		return
	}
	for i := range l.shards {
		shard := &l.shards[i]
		shard.mu.Lock()
		for keyID, st := range shard.entries {
			if st.isReclaimableAt(now) {
				delete(shard.entries, keyID)
				l.trackedKeys.Add(-1)
			}
		}
		shard.mu.Unlock()
	}
	for i := range l.modelShards {
		shard := &l.modelShards[i]
		shard.mu.Lock()
		for mKey, mst := range shard.entries {
			if mst.isReclaimableAt(now) {
				delete(shard.entries, mKey)
			}
		}
		shard.mu.Unlock()
	}
	l.invalidIPs.sweepExpired(now)
	l.globalIPs.sweepExpired(now)
	l.ipBan.sweepExpired(now)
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

func (l *trafficLimiter) reconcileGlobalIPs(scopeEpoch uint64, cfg GlobalTrafficLimits, revision uint64, effectiveAt time.Time) {
	if l == nil || l.globalIPs == nil {
		return
	}
	l.globalIPs.reconcileConfig(scopeEpoch, globalIPRateConfig{
		rpm:           cfg.IPRPM,
		burst:         cfg.IPBurst,
		rps:           cfg.IPRPS,
		rpsBurst:      cfg.IPRPSBurst,
		maxConcurrent: cfg.IPMaxConcurrent,
	}, revision, effectiveAt)
}

func (l *trafficLimiter) acquireGlobalIP(ip string, cfg GlobalTrafficLimits, scopeEpoch, snapshotRevision uint64, snapshotAppliedAt, now time.Time) trafficAcquireResult {
	if l == nil || l.globalIPs == nil {
		return trafficAcquireResult{allowed: true}
	}
	return l.globalIPs.acquire(ip, globalIPRateConfig{
		rpm:           cfg.IPRPM,
		burst:         cfg.IPBurst,
		rps:           cfg.IPRPS,
		rpsBurst:      cfg.IPRPSBurst,
		maxConcurrent: cfg.IPMaxConcurrent,
	}, scopeEpoch, snapshotRevision, snapshotAppliedAt, now)
}

func (l *trafficLimiter) acquireGlobalIPSlots(ip string, cfg GlobalTrafficLimits, scopeEpoch, snapshotRevision uint64, snapshotAppliedAt, now time.Time) trafficAcquireResult {
	if l == nil || l.globalIPs == nil {
		return trafficAcquireResult{allowed: true}
	}
	return l.globalIPs.acquireSlots(ip, globalIPRateConfig{
		rpm:           cfg.IPRPM,
		burst:         cfg.IPBurst,
		rps:           cfg.IPRPS,
		rpsBurst:      cfg.IPRPSBurst,
		maxConcurrent: cfg.IPMaxConcurrent,
	}, scopeEpoch, snapshotRevision, snapshotAppliedAt, now)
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

func (l *trafficLimiter) waitForQueueSlot(
	ctx context.Context,
	scopeKey string,
	scopeCap int,
	globalCap int,
	timeout time.Duration,
	observedSeq *queueSeqSnapshot,
) queueWaitStatus {
	if l == nil || l.queue == nil {
		return queueWaitFull
	}
	return l.queue.wait(ctx, scopeKey, scopeCap, globalCap, timeout, observedSeq)
}

func (l *trafficLimiter) wakeAllQueued() {
	if l == nil || l.queue == nil {
		return
	}
	l.queue.wakeAll()
}

func (l *trafficLimiter) reconcileAnomalyIPBan(cfg *compiledAnomalyIPBan, scopeEpoch, revision uint64, now time.Time) {
	if l == nil || l.ipBan == nil {
		return
	}
	l.ipBan.reconcile(cfg, scopeEpoch, revision, now)
}

func (l *trafficLimiter) checkIPBanned(ip string, scopeEpoch uint64, now time.Time) (bool, int, string) {
	if l == nil || l.ipBan == nil {
		return false, 0, ""
	}
	return l.ipBan.checkBanned(ip, scopeEpoch, now)
}

func (l *trafficLimiter) isIPBanned(clientIP string, scopeEpoch uint64, now time.Time) bool {
	if l == nil || l.ipBan == nil || clientIP == "" {
		return false
	}
	return l.ipBan.isBanned(clientIP, scopeEpoch, now)
}

func (l *trafficLimiter) recordIPFailure(ip string, scopeEpoch uint64, now time.Time) (bool, int, string) {
	if l == nil || l.ipBan == nil {
		return false, 0, ""
	}
	return l.ipBan.recordFailure(ip, scopeEpoch, now)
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
	return readBoundedBodyWithHint(r, limit, -1)
}

// readBoundedBodyWithHint reads up to limit bytes from r without over-allocating
// beyond limit+1 bytes. When sizeHint > 0 && sizeHint <= limit, initial
// allocation stays bounded at <= 64 KiB to prevent slowloris amplification from
// spoofed Content-Length headers, and only jumps to sizeHint+1 once at least
// 1/4 of sizeHint real bytes have been read from the wire.
func readBoundedBodyWithHint(r io.Reader, limit, sizeHint int64) ([]byte, error) {
	return readBoundedBodyWithBudget(r, limit, sizeHint, nil)
}

var errPreReadBudgetExceeded = errors.New("in-flight pre-read memory budget exceeded")

type preReadMemoryBudget struct {
	mu         sync.Mutex
	globalMax  int64
	perKeyMax  int64
	globalUsed int64
	perKey     map[string]int64
}

func newPreReadMemoryBudget(globalMax, perKeyMax int64) *preReadMemoryBudget {
	if globalMax <= 0 {
		globalMax = defaultMaxGlobalPreReadBytes
	}
	if perKeyMax <= 0 || perKeyMax > globalMax {
		perKeyMax = defaultMaxPerKeyPreReadBytes
		if perKeyMax > globalMax {
			perKeyMax = globalMax
		}
	}
	return &preReadMemoryBudget{
		globalMax: globalMax,
		perKeyMax: perKeyMax,
		perKey:    make(map[string]int64),
	}
}

func (b *preReadMemoryBudget) tryReserve(keyID string, delta int64) bool {
	if b == nil || delta <= 0 {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.globalUsed+delta > b.globalMax {
		return false
	}
	if keyID != "" && b.perKey[keyID]+delta > b.perKeyMax {
		return false
	}
	b.globalUsed += delta
	if keyID != "" {
		b.perKey[keyID] += delta
	}
	return true
}

func (b *preReadMemoryBudget) release(keyID string, delta int64) {
	if b == nil || delta <= 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.globalUsed -= delta
	if b.globalUsed < 0 {
		b.globalUsed = 0
	}
	if keyID != "" {
		rem := b.perKey[keyID] - delta
		if rem <= 0 {
			delete(b.perKey, keyID)
		} else {
			b.perKey[keyID] = rem
		}
	}
}

func readBoundedBodyWithBudget(r io.Reader, limit, sizeHint int64, reserve func(int64) bool) ([]byte, error) {
	if r == nil {
		return nil, nil
	}
	if limit < 0 {
		return nil, &http.MaxBytesError{Limit: limit}
	}
	const (
		defaultInitialCap int64 = 512
		maxHintInitialCap int64 = 64 << 10
	)
	maxCap := int64(math.MaxInt)
	if limit < maxCap {
		maxCap = limit + 1
	}
	initCap := maxCap
	if sizeHint > 0 && sizeHint <= limit {
		hintCap := maxHintInitialCap
		if sizeHint < maxHintInitialCap {
			hintCap = sizeHint + 1
		}
		if hintCap < initCap {
			initCap = hintCap
		}
	} else if initCap > defaultInitialCap {
		initCap = defaultInitialCap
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
			curCap := int64(cap(buf))
			nextCap := maxCap
			if curCap < maxCap/2 {
				nextCap = curCap * 2
			}
			if reserve == nil && sizeHint > 0 && sizeHint <= limit && int64(len(buf)) >= sizeHint/4 {
				targetCap := maxCap
				if sizeHint < maxCap {
					targetCap = sizeHint + 1
				}
				if targetCap > nextCap {
					nextCap = targetCap
				}
			}
			if nextCap > maxCap {
				nextCap = maxCap
			}
			if nextCap <= curCap {
				return nil, &http.MaxBytesError{Limit: limit}
			}
			grown := make([]byte, len(buf), int(nextCap))
			copy(grown, buf)
			buf = grown
		}
		readEnd := cap(buf)
		if reserve != nil && int64(readEnd-len(buf)) > maxHintInitialCap {
			readEnd = len(buf) + int(maxHintInitialCap)
		}
		n, err := r.Read(buf[len(buf):readEnd])
		if n > 0 {
			buf = buf[:len(buf)+n]
			if int64(len(buf)) > limit {
				return nil, &http.MaxBytesError{Limit: limit}
			}
			if reserve != nil && !reserve(int64(n)) {
				return nil, errPreReadBudgetExceeded
			}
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
func (h *Handler) applyRequestBodyLimit(w http.ResponseWriter, r *http.Request, decision PolicyDecision) (*http.Request, func(), bool) {
	if decision.BodyLimit <= 0 || r == nil || r.Body == nil || r.Body == http.NoBody {
		return r, nil, true
	}
	if r.ContentLength < 0 && decision.BodyLimit <= maxChunkedPreReadBytes {
		origBody := r.Body
		limited := http.MaxBytesReader(w, origBody, decision.BodyLimit)
		var budget *preReadMemoryBudget
		if h.policyStore != nil {
			budget = h.policyStore.preReadBudget
		}
		var reservedBytes int64
		reserveDelta := func(delta int64) bool {
			if budget == nil || delta <= 0 {
				return true
			}
			if !budget.tryReserve(decision.KeyID, delta) {
				return false
			}
			reservedBytes += delta
			return true
		}
		releaseReserved := func() {
			if budget != nil && reservedBytes > 0 {
				budget.release(decision.KeyID, reservedBytes)
				reservedBytes = 0
			}
		}
		bodyBytes, err := readBoundedBodyWithBudget(limited, decision.BodyLimit, -1, reserveDelta)
		if err != nil {
			releaseReserved()
			_ = origBody.Close()
			if errors.Is(err, errPreReadBudgetExceeded) {
				writePolicyError(w, PolicyDecision{
					Allowed:           false,
					StatusCode:        http.StatusTooManyRequests,
					ErrorCode:         "pre_read_memory_budget_exceeded",
					Message:           "in-flight request body inspection memory budget exceeded",
					RetryAfterSeconds: 1,
					KeyID:             decision.KeyID,
					KeyDigest:         decision.KeyDigest,
					Revision:          decision.Revision,
				})
				return r, nil, false
			}
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				h.policyStore.recordBodyTooLarge()
				w.Header().Set("Connection", "close")
				writePolicyError(w, bodyTooLargeDecision(decision))
				return r, nil, false
			}
			http.Error(w, "failed to read request body", http.StatusBadRequest)
			return r, nil, false
		}
		_ = origBody.Close()

		var budgetRelease func()
		if budget != nil && reservedBytes > 0 {
			amt := reservedBytes
			reservedBytes = 0
			var releaseOnce sync.Once
			budgetRelease = func() {
				releaseOnce.Do(func() {
					budget.release(decision.KeyID, amt)
				})
			}
		}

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
		return cloned, budgetRelease, true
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
	return wrapped, nil, true
}
