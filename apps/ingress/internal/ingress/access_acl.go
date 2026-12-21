package ingress

import (
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	IPAccessModeAllowlist = "allowlist"
	IPAccessModeDenylist  = "denylist"
	MaxIPAccessEntries    = 256

	EndpointAccessModeAllowlist = "allowlist"
	EndpointAccessModeDenylist  = "denylist"
	MaxEndpointAccessProtocols  = 32
	MaxEndpointAccessEndpoints  = 64
	MaxEndpointPatternLength    = 256

	ProtocolOpenAIChat           = "openai_chat"
	ProtocolOpenAIResponses      = "openai_responses"
	ProtocolOpenAIResponsesWS    = "openai_responses_ws"
	ProtocolOpenAICompletions    = "openai_completions"
	ProtocolOpenAIEmbeddings     = "openai_embeddings"
	ProtocolOpenAIImages         = "openai_images"
	ProtocolOpenAIAudio          = "openai_audio"
	ProtocolOpenAIModels         = "openai_models"
	ProtocolAnthropicMessages    = "anthropic_messages"
	ProtocolGeminiGenerate       = "gemini_generate"
	ProtocolGeminiModels         = "gemini_models"
	ProtocolWebSocket            = "websocket"
	ProtocolCPASpecialUngoverned = "cpa_special_ungoverned"
)

var canonicalEndpointProtocols = map[string]struct{}{
	ProtocolOpenAIChat:           {},
	ProtocolOpenAIResponses:      {},
	ProtocolOpenAIResponsesWS:    {},
	ProtocolOpenAICompletions:    {},
	ProtocolOpenAIEmbeddings:     {},
	ProtocolOpenAIImages:         {},
	ProtocolOpenAIAudio:          {},
	ProtocolOpenAIModels:         {},
	ProtocolAnthropicMessages:    {},
	ProtocolGeminiGenerate:       {},
	ProtocolGeminiModels:         {},
	ProtocolWebSocket:            {},
	ProtocolCPASpecialUngoverned: {},
}

// IPAccessSpec defines IP/CIDR allowlist or denylist access rules (global scope).
type IPAccessSpec struct {
	RuleID string   `json:"ruleId"`
	Mode   string   `json:"mode"`
	CIDRs  []string `json:"cidrs"`
}

// KeyIPAccessSpec defines per-key IP/CIDR allowlist or denylist access rules.
type KeyIPAccessSpec struct {
	PolicyID       string   `json:"policyId"`
	PolicyRevision int64    `json:"policyRevision"`
	RuleID         string   `json:"ruleId"`
	Mode           string   `json:"mode"`
	CIDRs          []string `json:"cidrs"`
}

// EndpointAccessSpec defines endpoint/protocol allowlist or denylist rules (global scope).
type EndpointAccessSpec struct {
	RuleID                     string   `json:"ruleId"`
	Mode                       string   `json:"mode"`
	Protocols                  []string `json:"protocols,omitempty"`
	Endpoints                  []string `json:"endpoints,omitempty"`
	DenyUngovernedSpecialPaths bool     `json:"denyUngovernedSpecialPaths,omitempty"`
}

// KeyEndpointAccessSpec defines per-key endpoint/protocol allowlist or denylist rules.
type KeyEndpointAccessSpec struct {
	PolicyID                   string   `json:"policyId"`
	PolicyRevision             int64    `json:"policyRevision"`
	RuleID                     string   `json:"ruleId"`
	Mode                       string   `json:"mode"`
	Protocols                  []string `json:"protocols,omitempty"`
	Endpoints                  []string `json:"endpoints,omitempty"`
	DenyUngovernedSpecialPaths bool     `json:"denyUngovernedSpecialPaths,omitempty"`
}

// GlobalAccessLimits defines global IP, endpoint/protocol, schedule, and anomaly IP ban controls.
type GlobalAccessLimits struct {
	IPAccess       *IPAccessSpec       `json:"ipAccess,omitempty"`
	EndpointAccess *EndpointAccessSpec `json:"endpointAccess,omitempty"`
	ScheduleAccess *ScheduleAccessSpec `json:"scheduleAccess,omitempty"`
	AnomalyIPBan   *AnomalyIPBanSpec   `json:"anomalyIpBan,omitempty"`
}

// IsZero reports whether all global access sub-specs are nil.
func (g GlobalAccessLimits) IsZero() bool {
	return g.IPAccess == nil && g.EndpointAccess == nil && g.ScheduleAccess == nil && g.AnomalyIPBan == nil
}

type compiledIPAccess struct {
	policyID       string
	policyRevision int64
	ruleID         string
	mode           string
	prefixes       []netip.Prefix
}

type compiledEndpointAccess struct {
	policyID                   string
	policyRevision             int64
	ruleID                     string
	mode                       string
	protocols                  map[string]struct{}
	exactEndpoints             map[string]struct{}
	prefixEndpoints            []string
	denyUngovernedSpecialPaths bool
}

type compiledGlobalAccess struct {
	ipAccess       *compiledIPAccess
	endpointAccess *compiledEndpointAccess
	scheduleAccess *compiledScheduleAccess
	anomalyIPBan   *compiledAnomalyIPBan
}

// ParseIPAccessCIDRs parses, normalizes (including IPv4-mapped IPv6 unmapping),
// and deduplicates up to MaxIPAccessEntries IP addresses or CIDR ranges.
func ParseIPAccessCIDRs(entries []string) ([]netip.Prefix, []string, error) {
	if len(entries) > MaxIPAccessEntries {
		return nil, nil, fmt.Errorf("cidr count %d exceeds maximum %d", len(entries), MaxIPAccessEntries)
	}
	prefixes := make([]netip.Prefix, 0, len(entries))
	normalized := make([]string, 0, len(entries))
	seen := make(map[netip.Prefix]struct{}, len(entries))
	for i, raw := range entries {
		p, err := parseNormalizedIPAccessPrefix(raw)
		if err != nil {
			return nil, nil, fmt.Errorf("cidrs[%d]: %w", i, err)
		}
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}
		prefixes = append(prefixes, p)
		normalized = append(normalized, p.String())
	}
	return prefixes, normalized, nil
}

func parseNormalizedIPAccessPrefix(raw string) (netip.Prefix, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return netip.Prefix{}, errors.New("entry must not be empty")
	}
	if strings.ContainsRune(trimmed, '%') {
		return netip.Prefix{}, fmt.Errorf("zone is not allowed in %q", trimmed)
	}
	if strings.Contains(trimmed, "/") {
		p, err := netip.ParsePrefix(trimmed)
		if err != nil {
			return netip.Prefix{}, fmt.Errorf("invalid CIDR %q: %w", trimmed, err)
		}
		if p.Addr().Zone() != "" {
			return netip.Prefix{}, fmt.Errorf("zone is not allowed in %q", trimmed)
		}
		if p.Addr().Is4In6() {
			if p.Bits() < 96 {
				return netip.Prefix{}, fmt.Errorf("IPv4-mapped IPv6 CIDR %q must have prefix length >= 96", trimmed)
			}
			p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
		}
		return p.Masked(), nil
	}
	addr, err := netip.ParseAddr(trimmed)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("invalid IP %q: %w", trimmed, err)
	}
	if addr.Zone() != "" {
		return netip.Prefix{}, fmt.Errorf("zone is not allowed in %q", trimmed)
	}
	addr = addr.Unmap()
	return netip.PrefixFrom(addr, addr.BitLen()), nil
}

func validateAndCompileIPAccessSpec(
	scopeDesc string,
	policyID string,
	policyRevision int64,
	hasPolicyMeta bool,
	ruleID string,
	mode string,
	cidrs []string,
) ([]string, *compiledIPAccess, error) {
	if hasPolicyMeta {
		policyID = strings.TrimSpace(policyID)
		if !isValidPolicyIDField(policyID) {
			return nil, nil, fmt.Errorf("%s missing valid policyId", scopeDesc)
		}
		if policyRevision < 0 {
			return nil, nil, fmt.Errorf("%s has negative policyRevision %d", scopeDesc, policyRevision)
		}
	}
	if !isValidRuleID(ruleID) {
		return nil, nil, fmt.Errorf("%s has invalid ruleId %q", scopeDesc, ruleID)
	}
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode != IPAccessModeAllowlist && mode != IPAccessModeDenylist {
		return nil, nil, fmt.Errorf("%s has invalid mode %q", scopeDesc, mode)
	}
	if len(cidrs) > MaxIPAccessEntries {
		return nil, nil, fmt.Errorf("%s cidrs count %d exceeds maximum %d", scopeDesc, len(cidrs), MaxIPAccessEntries)
	}
	prefixes, normalized, err := ParseIPAccessCIDRs(cidrs)
	if err != nil {
		return nil, nil, fmt.Errorf("%s %w", scopeDesc, err)
	}
	if mode == IPAccessModeDenylist && len(prefixes) == 0 {
		return nil, nil, fmt.Errorf("%s denylist requires at least 1 CIDR entry", scopeDesc)
	}
	return normalized, &compiledIPAccess{
		policyID:       policyID,
		policyRevision: policyRevision,
		ruleID:         ruleID,
		mode:           mode,
		prefixes:       prefixes,
	}, nil
}

func validateAndCompileGlobalIPAccess(raw *IPAccessSpec) (*IPAccessSpec, *compiledIPAccess, error) {
	if raw == nil {
		return nil, nil, nil
	}
	normalized, compiled, err := validateAndCompileIPAccessSpec(
		"policy snapshot globalAccess.ipAccess",
		"",
		0,
		false,
		raw.RuleID,
		raw.Mode,
		raw.CIDRs,
	)
	if err != nil {
		return nil, nil, err
	}
	spec := &IPAccessSpec{
		RuleID: compiled.ruleID,
		Mode:   compiled.mode,
		CIDRs:  normalized,
	}
	return spec, compiled, nil
}

func validateAndCompileKeyIPAccess(keyID string, raw *KeyIPAccessSpec) (*KeyIPAccessSpec, *compiledIPAccess, error) {
	if raw == nil {
		return nil, nil, nil
	}
	normalized, compiled, err := validateAndCompileIPAccessSpec(
		fmt.Sprintf("policy snapshot key %q ipAccess", keyID),
		raw.PolicyID,
		raw.PolicyRevision,
		true,
		raw.RuleID,
		raw.Mode,
		raw.CIDRs,
	)
	if err != nil {
		return nil, nil, err
	}
	spec := &KeyIPAccessSpec{
		PolicyID:       compiled.policyID,
		PolicyRevision: compiled.policyRevision,
		RuleID:         compiled.ruleID,
		Mode:           compiled.mode,
		CIDRs:          normalized,
	}
	return spec, compiled, nil
}

func (a *compiledIPAccess) allowsIP(clientIP string) bool {
	if a == nil {
		return true
	}
	addr, ok := parseRequestIP(clientIP)
	if !ok || !addr.IsValid() {
		return false
	}
	addr = addr.Unmap()
	matched := false
	for _, prefix := range a.prefixes {
		if prefix.Contains(addr) {
			matched = true
			break
		}
	}
	switch a.mode {
	case IPAccessModeAllowlist:
		return matched
	case IPAccessModeDenylist:
		return !matched
	default:
		return false
	}
}

func normalizeEndpointPattern(raw string) (normalized string, isPrefix bool, err error) {
	if raw == "" || !utf8.ValidString(raw) || strings.TrimSpace(raw) != raw {
		return "", false, errors.New("endpoint pattern must be non-empty without surrounding whitespace")
	}
	if len(raw) > MaxEndpointPatternLength {
		return "", false, fmt.Errorf("endpoint pattern length %d exceeds maximum %d", len(raw), MaxEndpointPatternLength)
	}
	if !strings.HasPrefix(raw, "/") {
		return "", false, fmt.Errorf("endpoint %q must start with '/'", raw)
	}
	for _, r := range raw {
		if unicode.IsControl(r) {
			return "", false, fmt.Errorf("endpoint %q contains control characters", raw)
		}
	}
	if strings.ContainsAny(raw, "?#\\") || strings.Contains(raw, "//") {
		return "", false, fmt.Errorf("endpoint %q contains invalid characters or double slashes", raw)
	}
	lower := strings.ToLower(raw)
	if strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c") || strings.Contains(lower, "%00") {
		return "", false, fmt.Errorf("endpoint %q contains encoded slash or null byte", raw)
	}
	for _, seg := range strings.Split(raw[1:], "/") {
		if seg == "." || seg == ".." {
			return "", false, fmt.Errorf("endpoint %q contains dot path traversal segment", raw)
		}
	}
	if strings.HasSuffix(raw, "/*") {
		base := strings.TrimSuffix(raw, "/*")
		if base == "" || strings.ContainsRune(base, '*') || path.Clean(base) != base {
			return "", false, fmt.Errorf("endpoint prefix %q is invalid", raw)
		}
		return base + "/*", true, nil
	}
	if strings.ContainsRune(raw, '*') || path.Clean(raw) != raw {
		return "", false, fmt.Errorf("endpoint %q is not a normalized path", raw)
	}
	return raw, false, nil
}

func validateAndCompileEndpointAccessSpec(
	scopeDesc string,
	policyID string,
	policyRevision int64,
	hasPolicyMeta bool,
	ruleID string,
	mode string,
	protocols []string,
	endpoints []string,
	denyUngovernedSpecialPaths bool,
) ([]string, []string, *compiledEndpointAccess, error) {
	if hasPolicyMeta {
		policyID = strings.TrimSpace(policyID)
		if !isValidPolicyIDField(policyID) {
			return nil, nil, nil, fmt.Errorf("%s missing valid policyId", scopeDesc)
		}
		if policyRevision < 0 {
			return nil, nil, nil, fmt.Errorf("%s has negative policyRevision %d", scopeDesc, policyRevision)
		}
	}
	if !isValidRuleID(ruleID) {
		return nil, nil, nil, fmt.Errorf("%s has invalid ruleId %q", scopeDesc, ruleID)
	}
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode != EndpointAccessModeAllowlist && mode != EndpointAccessModeDenylist {
		return nil, nil, nil, fmt.Errorf("%s has invalid mode %q", scopeDesc, mode)
	}
	if len(protocols) > MaxEndpointAccessProtocols {
		return nil, nil, nil, fmt.Errorf("%s protocols count %d exceeds maximum %d", scopeDesc, len(protocols), MaxEndpointAccessProtocols)
	}
	if len(endpoints) > MaxEndpointAccessEndpoints {
		return nil, nil, nil, fmt.Errorf("%s endpoints count %d exceeds maximum %d", scopeDesc, len(endpoints), MaxEndpointAccessEndpoints)
	}

	protoSet := make(map[string]struct{}, len(protocols))
	normProtocols := make([]string, 0, len(protocols))
	for i, p := range protocols {
		pNorm := strings.ToLower(strings.TrimSpace(p))
		if _, ok := canonicalEndpointProtocols[pNorm]; !ok {
			return nil, nil, nil, fmt.Errorf("%s protocols[%d] %q is not a canonical protocol", scopeDesc, i, p)
		}
		if _, dup := protoSet[pNorm]; dup {
			continue
		}
		protoSet[pNorm] = struct{}{}
		normProtocols = append(normProtocols, pNorm)
	}

	exactSet := make(map[string]struct{}, len(endpoints))
	var prefixes []string
	prefixSeen := make(map[string]struct{})
	normEndpoints := make([]string, 0, len(endpoints))
	for i, ep := range endpoints {
		normEP, isPref, err := normalizeEndpointPattern(ep)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("%s endpoints[%d]: %w", scopeDesc, i, err)
		}
		if isPref {
			base := strings.TrimSuffix(normEP, "/*")
			if _, dup := prefixSeen[base]; dup {
				continue
			}
			prefixSeen[base] = struct{}{}
			prefixes = append(prefixes, base)
		} else {
			if _, dup := exactSet[normEP]; dup {
				continue
			}
			exactSet[normEP] = struct{}{}
		}
		normEndpoints = append(normEndpoints, normEP)
	}

	if mode == EndpointAccessModeDenylist && len(normProtocols) == 0 && len(normEndpoints) == 0 && !denyUngovernedSpecialPaths {
		return nil, nil, nil, fmt.Errorf("%s denylist requires at least one protocol, endpoint, or denyUngovernedSpecialPaths=true", scopeDesc)
	}

	return normProtocols, normEndpoints, &compiledEndpointAccess{
		policyID:                   policyID,
		policyRevision:             policyRevision,
		ruleID:                     ruleID,
		mode:                       mode,
		protocols:                  protoSet,
		exactEndpoints:             exactSet,
		prefixEndpoints:            prefixes,
		denyUngovernedSpecialPaths: denyUngovernedSpecialPaths,
	}, nil
}

func validateAndCompileGlobalEndpointAccess(raw *EndpointAccessSpec) (*EndpointAccessSpec, *compiledEndpointAccess, error) {
	if raw == nil {
		return nil, nil, nil
	}
	normProtos, normEPs, compiled, err := validateAndCompileEndpointAccessSpec(
		"policy snapshot globalAccess.endpointAccess",
		"",
		0,
		false,
		raw.RuleID,
		raw.Mode,
		raw.Protocols,
		raw.Endpoints,
		raw.DenyUngovernedSpecialPaths,
	)
	if err != nil {
		return nil, nil, err
	}
	spec := &EndpointAccessSpec{
		RuleID:                     compiled.ruleID,
		Mode:                       compiled.mode,
		Protocols:                  normProtos,
		Endpoints:                  normEPs,
		DenyUngovernedSpecialPaths: compiled.denyUngovernedSpecialPaths,
	}
	return spec, compiled, nil
}

func validateAndCompileKeyEndpointAccess(keyID string, raw *KeyEndpointAccessSpec) (*KeyEndpointAccessSpec, *compiledEndpointAccess, error) {
	if raw == nil {
		return nil, nil, nil
	}
	normProtos, normEPs, compiled, err := validateAndCompileEndpointAccessSpec(
		fmt.Sprintf("policy snapshot key %q endpointAccess", keyID),
		raw.PolicyID,
		raw.PolicyRevision,
		true,
		raw.RuleID,
		raw.Mode,
		raw.Protocols,
		raw.Endpoints,
		raw.DenyUngovernedSpecialPaths,
	)
	if err != nil {
		return nil, nil, err
	}
	spec := &KeyEndpointAccessSpec{
		PolicyID:                   compiled.policyID,
		PolicyRevision:             compiled.policyRevision,
		RuleID:                     compiled.ruleID,
		Mode:                       compiled.mode,
		Protocols:                  normProtos,
		Endpoints:                  normEPs,
		DenyUngovernedSpecialPaths: compiled.denyUngovernedSpecialPaths,
	}
	return spec, compiled, nil
}

func cloneIPAccessSpec(src *IPAccessSpec) *IPAccessSpec {
	if src == nil {
		return nil
	}
	cp := *src
	cp.CIDRs = slices.Clone(src.CIDRs)
	return &cp
}

func cloneKeyIPAccessSpec(src *KeyIPAccessSpec) *KeyIPAccessSpec {
	if src == nil {
		return nil
	}
	cp := *src
	cp.CIDRs = slices.Clone(src.CIDRs)
	return &cp
}

func cloneEndpointAccessSpec(src *EndpointAccessSpec) *EndpointAccessSpec {
	if src == nil {
		return nil
	}
	cp := *src
	cp.Protocols = slices.Clone(src.Protocols)
	cp.Endpoints = slices.Clone(src.Endpoints)
	return &cp
}

func cloneKeyEndpointAccessSpec(src *KeyEndpointAccessSpec) *KeyEndpointAccessSpec {
	if src == nil {
		return nil
	}
	cp := *src
	cp.Protocols = slices.Clone(src.Protocols)
	cp.Endpoints = slices.Clone(src.Endpoints)
	return &cp
}

func cloneGlobalAccessLimits(src *GlobalAccessLimits) *GlobalAccessLimits {
	if src == nil {
		return nil
	}
	return &GlobalAccessLimits{
		IPAccess:       cloneIPAccessSpec(src.IPAccess),
		EndpointAccess: cloneEndpointAccessSpec(src.EndpointAccess),
		ScheduleAccess: cloneScheduleAccessSpec(src.ScheduleAccess),
		AnomalyIPBan:   cloneAnomalyIPBanSpec(src.AnomalyIPBan),
	}
}

func validateAndCompileGlobalAccess(raw *GlobalAccessLimits) (*GlobalAccessLimits, compiledGlobalAccess, error) {
	if raw == nil {
		return nil, compiledGlobalAccess{}, nil
	}
	ipSpec, compiledIP, err := validateAndCompileGlobalIPAccess(raw.IPAccess)
	if err != nil {
		return nil, compiledGlobalAccess{}, err
	}
	epSpec, compiledEP, err := validateAndCompileGlobalEndpointAccess(raw.EndpointAccess)
	if err != nil {
		return nil, compiledGlobalAccess{}, err
	}
	schedSpec, compiledSched, err := validateAndCompileGlobalScheduleAccess(raw.ScheduleAccess)
	if err != nil {
		return nil, compiledGlobalAccess{}, err
	}
	banSpec, compiledBan, err := validateAndCompileGlobalAnomalyIPBan(raw.AnomalyIPBan)
	if err != nil {
		return nil, compiledGlobalAccess{}, err
	}
	if ipSpec == nil && epSpec == nil && schedSpec == nil && banSpec == nil {
		return nil, compiledGlobalAccess{}, nil
	}
	seenRuleIDs := make(map[string]string, 4)
	checkRuleID := func(field, id string) error {
		if id == "" {
			return nil
		}
		if prev, dup := seenRuleIDs[id]; dup {
			return fmt.Errorf("policy snapshot globalAccess.%s duplicates ruleId %q already used by %s", field, id, prev)
		}
		seenRuleIDs[id] = field
		return nil
	}
	if ipSpec != nil {
		if err := checkRuleID("ipAccess", ipSpec.RuleID); err != nil {
			return nil, compiledGlobalAccess{}, err
		}
	}
	if epSpec != nil {
		if err := checkRuleID("endpointAccess", epSpec.RuleID); err != nil {
			return nil, compiledGlobalAccess{}, err
		}
	}
	if schedSpec != nil {
		if err := checkRuleID("scheduleAccess", schedSpec.RuleID); err != nil {
			return nil, compiledGlobalAccess{}, err
		}
	}
	if banSpec != nil {
		if err := checkRuleID("anomalyIpBan", banSpec.RuleID); err != nil {
			return nil, compiledGlobalAccess{}, err
		}
	}
	return &GlobalAccessLimits{
		IPAccess:       ipSpec,
		EndpointAccess: epSpec,
		ScheduleAccess: schedSpec,
		AnomalyIPBan:   banSpec,
	}, compiledGlobalAccess{
		ipAccess:       compiledIP,
		endpointAccess: compiledEP,
		scheduleAccess: compiledSched,
		anomalyIPBan:   compiledBan,
	}, nil
}

func isSafeAccessACLPath(r *http.Request) bool {
	if !isSafeModelACLPath(r) {
		return false
	}
	checkRawTarget := func(rawTarget string) bool {
		if rawTarget == "" {
			return true
		}
		if strings.IndexByte(rawTarget, '\\') >= 0 || strings.Contains(rawTarget, "//") || (strings.IndexByte(rawTarget, '%') >= 0 && hasDisallowedEscapedPathSeq(rawTarget)) {
			return false
		}
		for i := range len(rawTarget) {
			if rawTarget[i] < 0x20 || rawTarget[i] == 0x7f {
				return false
			}
		}
		rem := strings.TrimPrefix(rawTarget, "/")
		for {
			idx := strings.IndexByte(rem, '/')
			var seg string
			if idx < 0 {
				seg = rem
			} else {
				seg = rem[:idx]
			}
			if seg == "." || seg == ".." {
				return false
			}
			if strings.IndexByte(seg, '%') >= 0 {
				decoded, err := url.PathUnescape(seg)
				if err != nil || decoded == "." || decoded == ".." {
					return false
				}
			}
			if idx < 0 {
				break
			}
			rem = rem[idx+1:]
		}
		return true
	}
	if r.RequestURI != "" {
		rawTarget, _, _ := strings.Cut(r.RequestURI, "?")
		if !checkRawTarget(rawTarget) {
			return false
		}
	}
	if r.URL.RawPath != "" && !checkRawTarget(r.URL.RawPath) {
		return false
	}
	return true
}

func isSpecialUngovernedPath(p string) bool {
	switch {
	case p == "/v1/live" || strings.HasPrefix(p, "/v1/live/"),
		p == "/v1/realtime" || strings.HasPrefix(p, "/v1/realtime/"),
		p == "/v1/alpha/search" || strings.HasPrefix(p, "/v1/alpha/search/"),
		p == "/backend-api/codex/alpha/search" || strings.HasPrefix(p, "/backend-api/codex/alpha/search/"),
		p == "/muse-code" || strings.HasPrefix(p, "/muse-code/"),
		p == "/v1/tunnel" || strings.HasPrefix(p, "/v1/tunnel/"),
		p == "/v1/decisions" || strings.HasPrefix(p, "/v1/decisions/"),
		p == "/v1beta/interactions" || strings.HasPrefix(p, "/v1beta/interactions/"),
		p == "/v1/videos" || strings.HasPrefix(p, "/v1/videos/"),
		p == "/openai/v1/videos" || strings.HasPrefix(p, "/openai/v1/videos/"),
		p == "/v1/files" || strings.HasPrefix(p, "/v1/files/"):
		return true
	default:
		return false
	}
}

// isTrueWebSocketUpgrade returns true only for genuine HTTP/1.1 WebSocket
// upgrade handshakes (GET with Connection: upgrade and Upgrade: websocket).
// Used for protocol classification and 101 response gating so non-GET HTTP
// inference requests carrying a spoofed "Connection: upgrade" header cannot
// misclassify as WebSocket to evade HTTP endpoint/protocol ACLs.
func isTrueWebSocketUpgrade(r *http.Request) bool {
	if r == nil || r.Method != http.MethodGet {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket") {
		return false
	}
	for _, v := range r.Header.Values("Connection") {
		for _, part := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), "upgrade") {
				return true
			}
		}
	}
	return false
}

// isSafeSpecialUngovernedRequest returns true only when r has a canonical,
// traversal-free request path that matches one of the CPA special ungoverned
// route prefixes. Non-normalized paths (e.g. /v1/live/../v1/chat/completions)
// never receive the special-ungoverned classification.
func isSafeSpecialUngovernedRequest(r *http.Request) bool {
	if !isSafeAccessACLPath(r) {
		return false
	}
	return isSpecialUngovernedPath(r.URL.Path)
}

// ClassifyRequestProtocol returns the canonical endpoint protocol identifier for r,
// or empty string if the request path is unsafe or does not match a known protocol.
func ClassifyRequestProtocol(r *http.Request) string {
	if !isSafeAccessACLPath(r) {
		return ""
	}
	p := r.URL.Path
	if p == "/v1beta/interactions" || strings.HasPrefix(p, "/v1beta/interactions/") {
		return ProtocolGeminiGenerate
	}
	if isSpecialUngovernedPath(p) {
		return ProtocolCPASpecialUngoverned
	}
	// Classify known HTTP-only GET/HEAD model catalog/detail endpoints BEFORE
	// WebSocket upgrade detection so a GET /v1/models* or GET /v1beta/models*
	// request carrying "Upgrade: websocket" cannot reclassify as ProtocolWebSocket
	// and evade openai_models / gemini_models denylists (CPA serves them as 200 HTTP).
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		if p == "/v1/models" {
			return ProtocolOpenAIModels
		}
		if p == "/v1beta/models" {
			return ProtocolGeminiModels
		}
		if matched, _ := parseModelDetailGetPath(p); matched {
			if strings.HasPrefix(p, "/v1/models/") {
				return ProtocolOpenAIModels
			}
			if strings.HasPrefix(p, "/v1beta/models/") {
				return ProtocolGeminiModels
			}
		}
	}
	if isTrueWebSocketUpgrade(r) {
		if p == "/v1/responses" || p == "/backend-api/codex/responses" {
			return ProtocolOpenAIResponsesWS
		}
		return ProtocolWebSocket
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return ""
	}
	if r.Method != http.MethodPost {
		return ""
	}
	if matched, _, _ := parseGeminiInferencePath(p); matched {
		return ProtocolGeminiGenerate
	}
	switch p {
	case "/v1/chat/completions":
		return ProtocolOpenAIChat
	case "/v1/responses", "/v1/responses/compact", "/backend-api/codex/responses", "/backend-api/codex/responses/compact":
		return ProtocolOpenAIResponses
	case "/v1/completions":
		return ProtocolOpenAICompletions
	case "/v1/embeddings":
		return ProtocolOpenAIEmbeddings
	case "/v1/images/generations", "/v1/images/edits", "/v1/images/variations":
		return ProtocolOpenAIImages
	case "/v1/audio/speech", "/v1/audio/transcriptions", "/v1/audio/translations", "/v1/tts":
		return ProtocolOpenAIAudio
	case "/v1/messages", "/v1/messages/count_tokens":
		return ProtocolAnthropicMessages
	default:
		return ""
	}
}

func (a *compiledEndpointAccess) allowsRequest(r *http.Request) bool {
	if a == nil {
		return true
	}
	if !isSafeAccessACLPath(r) {
		return false
	}
	p := r.URL.Path
	proto := ClassifyRequestProtocol(r)
	return a.allowsPathAndProtocol(p, proto, isSpecialUngovernedPath(p))
}

func (a *compiledEndpointAccess) allowsPathAndProtocol(p, proto string, specialUngoverned bool) bool {
	if a == nil {
		return true
	}
	if p == "" {
		return false
	}
	if a.denyUngovernedSpecialPaths && (specialUngoverned || proto == "" || proto == ProtocolWebSocket) {
		return false
	}
	matched := false
	if proto != "" {
		if _, ok := a.protocols[proto]; ok {
			matched = true
		}
	}
	if !matched && specialUngoverned {
		if _, ok := a.protocols[ProtocolCPASpecialUngoverned]; ok {
			matched = true
		}
	}
	if !matched {
		if _, ok := a.exactEndpoints[p]; ok {
			matched = true
		}
	}
	if !matched {
		for _, base := range a.prefixEndpoints {
			if p == base || strings.HasPrefix(p, base+"/") {
				matched = true
				break
			}
		}
	}
	switch a.mode {
	case EndpointAccessModeAllowlist:
		return matched
	case EndpointAccessModeDenylist:
		return !matched
	default:
		return false
	}
}
