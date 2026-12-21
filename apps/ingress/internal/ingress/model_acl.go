package ingress

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

const (
	ModelAccessModeAllowlist           = "allowlist"
	ModelAccessModeDenylist            = "denylist"
	MaxModelAccessEntries              = 256
	MaxModelSelectorLength             = 128
	maxModelACLPreReadBytes      int64 = 16 << 20
	maxModelACLPreReadCapBytes   int64 = 32 << 20
	defaultMaxGlobalPreReadBytes int64 = 256 << 20
	defaultMaxPerKeyPreReadBytes int64 = 160 << 20
	maxModelListResponseBytes    int64 = 16 << 20
	maxJSONSkipDepth                   = 256

	claudeCloakedModelPrefix = "claude-fable-5-dd-"
)

type modelEndpointKind uint8

const (
	modelEndpointGeneral modelEndpointKind = iota
	modelEndpointImages
	modelEndpointSpeech
)

// DefaultReservedModelPrefixes lists the built-in internal routing prefixes
// denied whenever a key's ModelAccess enables denyReservedPrefixes.
var DefaultReservedModelPrefixes = []string{"cpamp/"}

var errModelListFilterFailed = errors.New("model list response filter failed")

// KeyModelAccessSpec defines per-key model ACL policy bound to a client API key.
type KeyModelAccessSpec struct {
	PolicyID             string   `json:"policyId"`
	PolicyRevision       int64    `json:"policyRevision"`
	RuleID               string   `json:"ruleId"`
	Mode                 string   `json:"mode"`
	Models               []string `json:"models"`
	DenyReservedPrefixes bool     `json:"denyReservedPrefixes"`
}

type compiledModelAccess struct {
	policyID             string
	policyRevision       int64
	ruleID               string
	mode                 string
	models               map[string]struct{}
	denyReservedPrefixes bool
}

func (a *compiledModelAccess) equivalentTo(b *compiledModelAccess) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.mode == b.mode &&
		a.denyReservedPrefixes == b.denyReservedPrefixes &&
		maps.Equal(a.models, b.models)
}

func validateAndCompileKeyModelAccess(keyID string, raw *KeyModelAccessSpec) (*KeyModelAccessSpec, *compiledModelAccess, error) {
	if raw == nil {
		return nil, nil, nil
	}
	policyID := strings.TrimSpace(raw.PolicyID)
	if !isValidPolicyIDField(policyID) {
		return nil, nil, fmt.Errorf("policy snapshot key %q modelAccess missing valid policyId", keyID)
	}
	if raw.PolicyRevision < 0 {
		return nil, nil, fmt.Errorf("policy snapshot key %q has negative modelAccess.policyRevision %d", keyID, raw.PolicyRevision)
	}
	if !isValidRuleID(raw.RuleID) {
		return nil, nil, fmt.Errorf("policy snapshot key %q modelAccess has invalid ruleId %q", keyID, raw.RuleID)
	}
	if raw.Mode != ModelAccessModeAllowlist && raw.Mode != ModelAccessModeDenylist {
		return nil, nil, fmt.Errorf("policy snapshot key %q modelAccess has invalid mode %q", keyID, raw.Mode)
	}
	if len(raw.Models) > MaxModelAccessEntries {
		return nil, nil, fmt.Errorf("policy snapshot key %q modelAccess models count %d exceeds maximum %d", keyID, len(raw.Models), MaxModelAccessEntries)
	}

	modelsCopy := make([]string, len(raw.Models))
	seenRaw := make(map[string]struct{}, len(raw.Models))
	modelSet := make(map[string]struct{}, len(raw.Models))
	for i, m := range raw.Models {
		if !isValidModelName(m) {
			return nil, nil, fmt.Errorf("policy snapshot key %q modelAccess models[%d] %q is invalid", keyID, i, m)
		}
		folded := strings.ToLower(m)
		if _, dup := seenRaw[folded]; dup {
			return nil, nil, fmt.Errorf("policy snapshot key %q modelAccess contains duplicate model %q", keyID, m)
		}
		seenRaw[folded] = struct{}{}
		modelSet[folded] = struct{}{}
		// For denylists, also include the CPA-canonical form (with reserved-prefix
		// rejection decoupled) so alias entries like "tts-1", "models/gemini-2.5-pro",
		// "xai/grok-imagine-image", "gpt-5(high)", or explicit "cpamp/foo(high)"
		// when denyReservedPrefixes=false cannot be bypassed via equivalent forms.
		if raw.Mode == ModelAccessModeDenylist {
			if canon, _, err := canonicalizeRequestModelWithOptions(m, modelEndpointGeneral, true, nil, false); err == nil && canon != "" {
				modelSet[canon] = struct{}{}
			}
		}
		modelsCopy[i] = m
	}
	spec := &KeyModelAccessSpec{
		PolicyID:             policyID,
		PolicyRevision:       raw.PolicyRevision,
		RuleID:               raw.RuleID,
		Mode:                 raw.Mode,
		Models:               modelsCopy,
		DenyReservedPrefixes: raw.DenyReservedPrefixes,
	}
	compiled := &compiledModelAccess{
		policyID:             spec.PolicyID,
		policyRevision:       spec.PolicyRevision,
		ruleID:               spec.RuleID,
		mode:                 spec.Mode,
		models:               modelSet,
		denyReservedPrefixes: spec.DenyReservedPrefixes,
	}
	return spec, compiled, nil
}

func cloneKeyModelAccess(src *KeyModelAccessSpec) *KeyModelAccessSpec {
	if src == nil {
		return nil
	}
	cp := *src
	if src.Models != nil {
		cp.Models = slices.Clone(src.Models)
	}
	return &cp
}

func isValidModelName(m string) bool {
	if m == "" || !utf8.ValidString(m) || strings.TrimSpace(m) != m {
		return false
	}
	for _, r := range m {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func normalizeReservedModelPrefixes(extra []string) []string {
	out := make([]string, 0, len(DefaultReservedModelPrefixes)+len(extra))
	seen := make(map[string]struct{}, len(DefaultReservedModelPrefixes)+len(extra))
	add := func(raw string) {
		p := strings.TrimSpace(raw)
		if p == "" || !utf8.ValidString(p) {
			return
		}
		for _, r := range p {
			if unicode.IsControl(r) {
				return
			}
		}
		key := strings.ToLower(p)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		out = append(out, key)
	}
	for _, p := range DefaultReservedModelPrefixes {
		add(p)
	}
	for _, p := range extra {
		add(p)
	}
	return out
}

func matchesReservedModelPrefix(model string, prefixes []string) bool {
	if model == "" || len(prefixes) == 0 {
		return false
	}
	lower := strings.ToLower(model)
	for _, prefix := range prefixes {
		if prefix != "" && strings.HasPrefix(lower, strings.ToLower(prefix)) {
			return true
		}
	}
	return false
}

func hasClaudeCloakedPrefix(s string) bool {
	return len(s) >= len(claudeCloakedModelPrefix) &&
		strings.EqualFold(s[:len(claudeCloakedModelPrefix)], claudeCloakedModelPrefix)
}

func reverseRunes(s string) string {
	runes := []rune(s)
	for i, j := 0, len(runes)-1; i < j; i, j = i+1, j-1 {
		runes[i], runes[j] = runes[j], runes[i]
	}
	return string(runes)
}

func stripLeadingModelsPrefixes(s string) string {
	const prefix = "models/"
	for len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix) {
		s = s[len(prefix):]
	}
	return s
}

func stripSingleThinkingSuffix(s string) (base string, hadSuffix bool, valid bool) {
	lastOpen := strings.LastIndex(s, "(")
	if lastOpen == -1 || !strings.HasSuffix(s, ")") {
		return s, false, true
	}
	base = strings.TrimSpace(s[:lastOpen])
	if !isValidModelName(base) {
		return "", true, false
	}
	return base, true, true
}

func hasControlRunes(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func hasSpaceRunes(s string) bool {
	for _, r := range s {
		if unicode.IsSpace(r) {
			return true
		}
	}
	return false
}

func canonicalizeBaseModel(raw string) (canonical string, candidates []string, ok bool) {
	if !isValidModelName(raw) {
		return "", nil, false
	}
	candidates = make([]string, 0, 5)
	candidates = append(candidates, raw)

	cur, hadOuter, valid := stripSingleThinkingSuffix(raw)
	if !valid {
		return "", candidates, false
	}
	if hadOuter {
		candidates = append(candidates, cur)
		if _, stillHasSuffix, suffixValid := stripSingleThinkingSuffix(cur); !suffixValid || stillHasSuffix {
			return "", candidates, false
		}
	}

	if hasClaudeCloakedPrefix(cur) {
		encoded := cur[len(claudeCloakedModelPrefix):]
		if encoded == "" {
			return "", candidates, false
		}
		uncloaked := reverseRunes(encoded)
		if uncloaked == "" || !utf8.ValidString(uncloaked) || hasControlRunes(uncloaked) {
			return "", candidates, false
		}
		if strings.Contains(uncloaked, "//") || strings.Contains(uncloaked, "\\") {
			return "", candidates, false
		}
		if trimmed := strings.TrimSpace(uncloaked); trimmed != "" {
			candidates = append(candidates, trimmed)
		}
		innerBase, hadInner, validInner := stripSingleThinkingSuffix(uncloaked)
		if !validInner {
			return "", candidates, false
		}
		if !hadInner && !isValidModelName(uncloaked) {
			return "", candidates, false
		}
		if hasSpaceRunes(innerBase) {
			return "", candidates, false
		}
		cur = innerBase
		candidates = append(candidates, cur)
	}

	if !isValidModelName(cur) || hasSpaceRunes(cur) || hasClaudeCloakedPrefix(cur) ||
		strings.Contains(raw, "//") || strings.Contains(raw, "\\") ||
		strings.Contains(cur, "//") || strings.Contains(cur, "\\") {
		return "", candidates, false
	}
	if _, stillHasSuffix, suffixValid := stripSingleThinkingSuffix(cur); !suffixValid || stillHasSuffix {
		return "", candidates, false
	}
	if strippedModels := stripLeadingModelsPrefixes(cur); strippedModels != cur {
		if strippedModels == "" || !isValidModelName(strippedModels) {
			return "", candidates, false
		}
		candidates = append(candidates, strippedModels)
	}

	return strings.ToLower(cur), candidates, true
}

func isCPAImagesAliasBase(lowerBase string) bool {
	switch lowerBase {
	case "gpt-image-1.5",
		"gpt-image-2",
		"gpt-image-2.5-flare",
		"gpt-image-2.5-sunburst",
		"gpt-image-2.5",
		"gpt-image-2.6-flare",
		"gpt-image-2.6-sunburst",
		"gpt-image-2.6",
		"grok-imagine-image",
		"grok-imagine-image-quality",
		"grok-imagine-image-2.0":
		return true
	default:
		return false
	}
}

func endpointKindForJSONPath(path string) modelEndpointKind {
	switch path {
	case "/v1/images/generations":
		return modelEndpointImages
	case "/v1/audio/speech", "/v1/tts":
		return modelEndpointSpeech
	default:
		return modelEndpointGeneral
	}
}

var (
	errModelAutoRejected   = errors.New("model alias \"auto\" is not allowed")
	errModelReservedPrefix = errors.New("model uses reserved internal prefix")
)

// CanonicalizeRequestedModel normalizes an entry requested model name using CPA's
// canonicalization rules: trim, lowercase, strip trailing thinking suffix (...),
// decode Claude cloaked prefix claude-fable-5-dd-<rev>, strip repeated models/
// prefix, normalize image/speech aliases, and reject "auto" and "cpamp/" prefixes.
func CanonicalizeRequestedModel(raw string) (string, error) {
	if !utf8.ValidString(raw) || hasControlRunes(raw) {
		return "", errors.New("invalid model name")
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > MaxModelSelectorLength || !isValidModelName(trimmed) {
		return "", errors.New("invalid model name")
	}
	canonical, _, err := canonicalizeRequestModel(trimmed, modelEndpointGeneral, true, nil)
	if err != nil {
		return "", err
	}
	if len(canonical) > MaxModelSelectorLength {
		return "", fmt.Errorf("canonical model name exceeds %d chars", MaxModelSelectorLength)
	}
	return canonical, nil
}

func canonicalizeRequestModel(raw string, endpoint modelEndpointKind, normalizeAllEndpointAliases bool, reservedPrefixes []string) (string, bool, error) {
	return canonicalizeRequestModelWithOptions(raw, endpoint, normalizeAllEndpointAliases, reservedPrefixes, true)
}

func canonicalizeRequestModelWithOptions(raw string, endpoint modelEndpointKind, normalizeAllEndpointAliases bool, reservedPrefixes []string, enforceReserved bool) (string, bool, error) {
	if !isValidModelName(raw) || len(raw) > MaxModelSelectorLength {
		return "", false, errors.New("invalid model name")
	}
	if enforceReserved && len(reservedPrefixes) == 0 {
		reservedPrefixes = DefaultReservedModelPrefixes
	}
	canonical, candidates, ok := canonicalizeBaseModel(raw)
	if enforceReserved {
		for _, cand := range candidates {
			if matchesReservedModelPrefix(cand, reservedPrefixes) {
				return "", true, errModelReservedPrefix
			}
		}
	}
	if !ok {
		return "", false, errors.New("invalid model name")
	}
	if canonical == "auto" {
		return "", false, errModelAutoRejected
	}
	for _, cand := range candidates {
		if strings.EqualFold(cand, "auto") {
			return "", false, errModelAutoRejected
		}
	}
	canonical = stripLeadingModelsPrefixes(canonical)
	if canonical == "" ||
		len(canonical) > MaxModelSelectorLength ||
		strings.HasPrefix(canonical, "/") ||
		strings.HasSuffix(canonical, "/") ||
		strings.Contains(canonical, "//") ||
		strings.Contains(canonical, "\\") ||
		!isValidModelName(canonical) {
		return "", false, errors.New("invalid model name")
	}
	if enforceReserved && matchesReservedModelPrefix(canonical, reservedPrefixes) {
		return "", true, errModelReservedPrefix
	}
	if canonical == "auto" {
		return "", false, errModelAutoRejected
	}

	if endpoint == modelEndpointImages || normalizeAllEndpointAliases {
		if strings.HasPrefix(canonical, "/") || strings.HasSuffix(canonical, "/") {
			return "", false, errors.New("invalid model name")
		}
		if idx := strings.LastIndexByte(canonical, '/'); idx >= 0 {
			prefixPart := canonical[:idx]
			basePart := canonical[idx+1:]
			if prefixPart == "" || basePart == "" ||
				strings.TrimSpace(prefixPart) != prefixPart ||
				strings.TrimSpace(basePart) != basePart {
				return "", false, errors.New("invalid model name")
			}
			if basePart == "auto" {
				return "", false, errModelAutoRejected
			}
			if isCPAImagesAliasBase(basePart) {
				canonical = basePart
			}
		}
	}
	if endpoint == modelEndpointSpeech || normalizeAllEndpointAliases {
		if strings.HasPrefix(canonical, "/") || strings.HasSuffix(canonical, "/") {
			return "", false, errors.New("invalid model name")
		}
		speechBase := canonical
		for _, vp := range []string{"xai/", "x-ai/", "grok/"} {
			if strings.HasPrefix(speechBase, vp) {
				rem := speechBase[len(vp):]
				if rem == "" || strings.TrimSpace(rem) != rem {
					return "", false, errors.New("invalid model name")
				}
				speechBase = rem
				break
			}
		}
		if speechBase == "auto" {
			return "", false, errModelAutoRejected
		}
		switch speechBase {
		case "tts-1", "tts-1-hd", "gpt-4o-mini-tts", "grok-tts":
			canonical = "grok-tts"
		case "grok-voice-tts-1.0":
			canonical = "grok-voice-tts-1.0"
		}
	}
	// Re-check reserved prefixes against the final canonical model name after
	// image/speech alias expansion (e.g. non-slash prefix "grok-" matching "tts-1" -> "grok-tts").
	if enforceReserved && matchesReservedModelPrefix(canonical, reservedPrefixes) {
		return "", true, errModelReservedPrefix
	}
	return canonical, false, nil
}

func (a *compiledModelAccess) allowsModel(model string, reservedPrefixes []string) (allowed bool, reserved bool) {
	return a.allowsModelForEndpoint(model, modelEndpointGeneral, reservedPrefixes)
}

func (a *compiledModelAccess) allowsModelForEndpoint(
	model string,
	endpoint modelEndpointKind,
	reservedPrefixes []string,
) (allowed bool, reserved bool) {
	if a == nil {
		return true, false
	}
	if !isValidModelName(model) {
		return false, false
	}

	canonical, candidates, ok := canonicalizeBaseModel(model)
	if a.denyReservedPrefixes {
		for _, cand := range candidates {
			if matchesReservedModelPrefix(cand, reservedPrefixes) {
				return false, true
			}
		}
	}
	if !ok {
		return false, false
	}

	// CPA's "auto" alias resolves dynamically to upstream models and must never be
	// admitted under any per-key model access rule (allowlist or denylist).
	if canonical == "auto" {
		return false, false
	}
	for _, cand := range candidates {
		if strings.EqualFold(cand, "auto") {
			return false, false
		}
	}

	targetModel := canonical
	switch endpoint {
	case modelEndpointImages:
		if strings.HasPrefix(canonical, "/") || strings.HasSuffix(canonical, "/") {
			return false, false
		}
		if idx := strings.LastIndexByte(canonical, '/'); idx >= 0 {
			prefixPart := canonical[:idx]
			basePart := canonical[idx+1:]
			if prefixPart == "" || basePart == "" ||
				strings.TrimSpace(prefixPart) != prefixPart ||
				strings.TrimSpace(basePart) != basePart {
				return false, false
			}
			if basePart == "auto" {
				return false, false
			}
			candidates = append(candidates, basePart)
			if a.mode == ModelAccessModeDenylist && isCPAImagesAliasBase(basePart) {
				targetModel = basePart
			}
		}

	case modelEndpointSpeech:
		if strings.HasPrefix(canonical, "/") || strings.HasSuffix(canonical, "/") {
			return false, false
		}
		speechBase := canonical
		for _, vp := range []string{"xai/", "x-ai/", "grok/"} {
			if strings.HasPrefix(speechBase, vp) {
				rem := speechBase[len(vp):]
				if rem == "" || strings.TrimSpace(rem) != rem {
					return false, false
				}
				speechBase = rem
				break
			}
		}
		if speechBase == "auto" {
			return false, false
		}
		candidates = append(candidates, speechBase)
		switch speechBase {
		case "tts-1", "tts-1-hd", "gpt-4o-mini-tts", "grok-tts":
			targetModel = "grok-tts"
			candidates = append(candidates, "grok-tts")
		case "grok-voice-tts-1.0":
			targetModel = "grok-voice-tts-1.0"
			candidates = append(candidates, "grok-voice-tts-1.0")
		}
	}

	if a.denyReservedPrefixes {
		if matchesReservedModelPrefix(targetModel, reservedPrefixes) {
			return false, true
		}
		for _, cand := range candidates {
			if matchesReservedModelPrefix(cand, reservedPrefixes) {
				return false, true
			}
		}
	}

	switch a.mode {
	case ModelAccessModeAllowlist:
		if _, allowed = a.models[canonical]; allowed {
			return true, false
		}
		if endpoint == modelEndpointSpeech {
			_, allowed = a.models[targetModel]
			return allowed, false
		}
		return false, false
	case ModelAccessModeDenylist:
		if _, denied := a.models[targetModel]; denied {
			return false, false
		}
		for _, cand := range candidates {
			if _, denied := a.models[strings.ToLower(cand)]; denied {
				return false, false
			}
		}
		return true, false
	default:
		return false, false
	}
}
func isWebSocketUpgrade(r *http.Request) bool {
	if r == nil {
		return false
	}
	if strings.TrimSpace(r.Header.Get("Upgrade")) != "" {
		return true
	}
	for _, v := range r.Header.Values("Connection") {
		rem := v
		for {
			idx := strings.IndexByte(rem, ',')
			var part string
			if idx < 0 {
				part = rem
			} else {
				part = rem[:idx]
			}
			if strings.EqualFold(strings.TrimSpace(part), "upgrade") {
				return true
			}
			if idx < 0 {
				break
			}
			rem = rem[idx+1:]
		}
	}
	return false
}

func hasDisallowedEscapedPathSeq(escaped string) bool {
	for i := 0; i < len(escaped); i++ {
		if escaped[i] != '%' {
			continue
		}
		if i+2 >= len(escaped) {
			continue
		}
		c1 := escaped[i+1]
		c2 := escaped[i+2]
		if c1 == '2' && (c2 == 'f' || c2 == 'F') {
			return true
		}
		if c1 == '5' && (c2 == 'c' || c2 == 'C') {
			return true
		}
		if c1 == '0' && c2 == '0' {
			return true
		}
	}
	return false
}

func isSafeModelACLPath(r *http.Request) bool {
	if r == nil || r.URL == nil || r.URL.Path == "" {
		return false
	}
	path := r.URL.Path
	if path[0] != '/' || strings.Contains(path, "//") || strings.IndexByte(path, '\\') >= 0 {
		return false
	}
	for _, ch := range path {
		if unicode.IsControl(ch) {
			return false
		}
	}
	escaped := r.URL.EscapedPath()
	if strings.IndexByte(escaped, '%') >= 0 && hasDisallowedEscapedPathSeq(escaped) {
		return false
	}
	rem := path[1:]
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
		if idx < 0 {
			break
		}
		rem = rem[idx+1:]
	}
	return true
}

func isJSONModelInferencePath(path string) bool {
	switch path {
	case "/v1/chat/completions",
		"/v1/completions",
		"/v1/responses",
		"/v1/responses/compact",
		"/v1/embeddings",
		"/v1/moderations",
		"/v1/audio/speech",
		"/v1/images/generations",
		"/v1/tts",
		"/v1/messages",
		"/v1/messages/count_tokens",
		"/backend-api/codex/responses",
		"/backend-api/codex/responses/compact":
		return true
	default:
		return false
	}
}

func isValidGeminiAction(action string) bool {
	if action == "" {
		return false
	}
	for i := range len(action) {
		c := action[i]
		if i == 0 {
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')) {
				return false
			}
			continue
		}
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
			return false
		}
	}
	return true
}

func parseGeminiInferencePath(path string) (matched bool, model string, missingModel bool) {
	var remainder string
	switch {
	case strings.HasPrefix(path, "/v1beta/models/"):
		remainder = strings.TrimPrefix(path, "/v1beta/models/")
	case strings.HasPrefix(path, "/v1/models/"):
		remainder = strings.TrimPrefix(path, "/v1/models/")
	default:
		return false, "", false
	}
	lastColon := strings.LastIndexByte(remainder, ':')
	if lastColon < 0 {
		return false, "", false
	}
	action := remainder[lastColon+1:]
	if !isValidGeminiAction(action) {
		return false, "", false
	}
	rawModel := remainder[:lastColon]
	if rawModel == "" {
		return true, "", true
	}
	if strings.HasPrefix(rawModel, "/") || strings.HasSuffix(rawModel, "/") || strings.Contains(rawModel, "//") {
		return false, "", false
	}
	if !isValidModelName(rawModel) {
		return false, "", false
	}
	model = stripLeadingModelsPrefixes(rawModel)
	if model == "" {
		return true, "", true
	}
	if strings.HasPrefix(model, "/") || strings.HasSuffix(model, "/") || !isValidModelName(model) {
		return false, "", false
	}
	return true, model, false
}

func parseModelDetailGetPath(path string) (matched bool, model string) {
	var remainder string
	switch {
	case strings.HasPrefix(path, "/v1/models/"):
		remainder = strings.TrimPrefix(path, "/v1/models/")
	case strings.HasPrefix(path, "/v1beta/models/"):
		remainder = strings.TrimPrefix(path, "/v1beta/models/")
	default:
		return false, ""
	}
	if remainder == "" || strings.ContainsRune(remainder, ':') ||
		strings.HasPrefix(remainder, "/") || strings.HasSuffix(remainder, "/") || strings.Contains(remainder, "//") {
		return false, ""
	}
	if !isValidModelName(remainder) {
		return false, ""
	}
	model = stripLeadingModelsPrefixes(remainder)
	if model == "" || strings.HasPrefix(model, "/") || strings.HasSuffix(model, "/") || !isValidModelName(model) {
		return false, ""
	}
	return true, model
}

func hasNonIdentityContentEncoding(header http.Header) bool {
	if headerNominatedByConnection(header, "Content-Encoding") {
		return true
	}
	for _, raw := range header.Values("Content-Encoding") {
		for _, part := range strings.Split(raw, ",") {
			token := strings.TrimSpace(part)
			if token != "" && !strings.EqualFold(token, "identity") {
				return true
			}
		}
	}
	return false
}

func isAcceptableJSONContentType(header http.Header) bool {
	ct := strings.TrimSpace(header.Get("Content-Type"))
	if ct == "" {
		return true
	}
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return false
	}
	mediaType = strings.ToLower(mediaType)
	return mediaType == "application/json" || (strings.HasPrefix(mediaType, "application/") && strings.HasSuffix(mediaType, "+json"))
}

type modelExtractionResult struct {
	listFilter          *modelListFilterConfig
	rawModel            string
	canonicalModel      string
	endpoint            modelEndpointKind
	isCatalogList       bool
	bodyAlreadyBuffered bool
}

func (s *PolicyStore) evaluateModelAccess(
	r *http.Request,
	acl *compiledModelAccess,
	bodyLimit int64,
	bodyRuleID string,
	bodyPolicyRev int64,
	keyID string,
	keyDigest string,
	snapshotRevision int64,
	retryBody *bufferedRequestBody,
) (listFilter *modelListFilterConfig, denied *PolicyDecision) {
	res, denied := s.evaluateModelAccessAndExtract(
		r,
		acl,
		false,
		false,
		bodyLimit,
		bodyRuleID,
		bodyPolicyRev,
		keyID,
		keyDigest,
		snapshotRevision,
		retryBody,
	)
	return res.listFilter, denied
}

func (s *PolicyStore) evaluateModelAccessAndExtract(
	r *http.Request,
	acl *compiledModelAccess,
	needCanonical bool,
	hasAnyHardQuota bool,
	bodyLimit int64,
	bodyRuleID string,
	bodyPolicyRev int64,
	keyID string,
	keyDigest string,
	snapshotRevision int64,
	retryBody *bufferedRequestBody,
) (res modelExtractionResult, denied *PolicyDecision) {
	if acl == nil {
		if !needCanonical {
			return modelExtractionResult{}, nil
		}
		return s.extractCanonicalModelWithoutACL(
			r,
			hasAnyHardQuota,
			bodyLimit,
			bodyRuleID,
			bodyPolicyRev,
			keyID,
			keyDigest,
			snapshotRevision,
			retryBody,
		)
	}

	deny := func(status int, code, msg, requestedModel string) *PolicyDecision {
		s.rejectedModelACL.Add(1)
		return &PolicyDecision{
			Allowed:        false,
			StatusCode:     status,
			ErrorCode:      code,
			Message:        msg,
			RuleID:         acl.ruleID,
			PolicyRevision: acl.policyRevision,
			RequestedModel: requestedModel,
			KeyID:          keyID,
			KeyDigest:      keyDigest,
			Revision:       snapshotRevision,
		}
	}

	if r == nil || !isSafeModelACLPath(r) || isTrueWebSocketUpgrade(r) {
		return modelExtractionResult{}, deny(
			http.StatusForbidden,
			"model_acl_protocol_unsupported",
			"request protocol or path is not supported under model access control",
			"",
		)
	}

	path := r.URL.Path

	// Model list endpoints: allow into upstream with mandatory response filtering.
	if r.Method == http.MethodGet {
		if path == "/v1/models" {
			return modelExtractionResult{
				listFilter: &modelListFilterConfig{
					kind:             modelListKindOpenAI,
					acl:              acl,
					reservedPrefixes: s.reservedModelPrefixes,
				},
				isCatalogList: true,
			}, nil
		}
		if path == "/v1beta/models" {
			return modelExtractionResult{
				listFilter: &modelListFilterConfig{
					kind:             modelListKindGemini,
					acl:              acl,
					reservedPrefixes: s.reservedModelPrefixes,
				},
				isCatalogList: true,
			}, nil
		}
		if matched, model := parseModelDetailGetPath(path); matched {
			if d := s.checkModelAllowedDecision(acl, model, modelEndpointGeneral, keyID, keyDigest, snapshotRevision); d != nil {
				return modelExtractionResult{}, d
			}
			res := modelExtractionResult{rawModel: model, endpoint: modelEndpointGeneral}
			if needCanonical {
				canon, reserved, err := canonicalizeRequestModel(model, modelEndpointGeneral, true, s.reservedModelPrefixes)
				if err != nil {
					return modelExtractionResult{}, canonicalModelFailureDecision(err, reserved, model, keyID, keyDigest, snapshotRevision)
				}
				res.canonicalModel = canon
			}
			return res, nil
		}
		return modelExtractionResult{}, deny(
			http.StatusForbidden,
			"model_acl_protocol_unsupported",
			"request method or path is not supported under model access control",
			"",
		)
	}

	if r.Method != http.MethodPost {
		return modelExtractionResult{}, deny(
			http.StatusForbidden,
			"model_acl_protocol_unsupported",
			"request method is not supported under model access control",
			"",
		)
	}

	// Google Gemini path-based inference: /v1beta/models/<model>:<action> or /v1/models/<model>:<action>.
	if matched, model, missing := parseGeminiInferencePath(path); matched {
		if missing {
			return modelExtractionResult{}, deny(
				http.StatusBadRequest,
				"model_required",
				"request path is missing a valid model name",
				"",
			)
		}
		if d := s.checkModelAllowedDecision(acl, model, modelEndpointGeneral, keyID, keyDigest, snapshotRevision); d != nil {
			return modelExtractionResult{}, d
		}
		res := modelExtractionResult{rawModel: model, endpoint: modelEndpointGeneral}
		if needCanonical {
			canon, reserved, err := canonicalizeRequestModel(model, modelEndpointGeneral, true, s.reservedModelPrefixes)
			if err != nil {
				return modelExtractionResult{}, canonicalModelFailureDecision(err, reserved, model, keyID, keyDigest, snapshotRevision)
			}
			res.canonicalModel = canon
		}
		return res, nil
	}

	// OpenAI and Anthropic/Claude JSON inference endpoints.
	if !isJSONModelInferencePath(path) {
		return modelExtractionResult{}, deny(
			http.StatusForbidden,
			"model_acl_protocol_unsupported",
			"request path is not supported under model access control",
			"",
		)
	}

	if hasNonIdentityContentEncoding(r.Header) || !isAcceptableJSONContentType(r.Header) {
		return modelExtractionResult{}, deny(
			http.StatusForbidden,
			"model_acl_protocol_unsupported",
			"request content encoding or media type is not supported under model access control",
			"",
		)
	}

	if r.Body == nil || r.Body == http.NoBody {
		return modelExtractionResult{}, deny(
			http.StatusBadRequest,
			"model_required",
			"request body must be a JSON object containing a non-empty model field",
			"",
		)
	}

	bodyBytes, d := s.preReadJSONBodyForModel(r, bodyLimit, bodyRuleID, bodyPolicyRev, acl.ruleID, acl.policyRevision, true, keyID, keyDigest, snapshotRevision, retryBody)
	if d != nil {
		return modelExtractionResult{}, d
	}

	model, err := extractTopLevelModelFromJSON(bodyBytes)
	if err != nil {
		return modelExtractionResult{}, deny(
			http.StatusBadRequest,
			"model_required",
			"request body must be a JSON object with a single valid string model field",
			"",
		)
	}

	endpoint := endpointKindForJSONPath(path)
	if d := s.checkModelAllowedDecision(acl, model, endpoint, keyID, keyDigest, snapshotRevision); d != nil {
		return modelExtractionResult{}, d
	}
	out := modelExtractionResult{
		rawModel:            model,
		endpoint:            endpoint,
		bodyAlreadyBuffered: true,
	}
	if needCanonical {
		canon, reserved, err := canonicalizeRequestModel(model, endpoint, true, s.reservedModelPrefixes)
		if err != nil {
			return modelExtractionResult{}, canonicalModelFailureDecision(err, reserved, model, keyID, keyDigest, snapshotRevision)
		}
		out.canonicalModel = canon
	}
	return out, nil
}

func (s *PolicyStore) extractCanonicalModelWithoutACL(
	r *http.Request,
	hasAnyHardQuota bool,
	bodyLimit int64,
	bodyRuleID string,
	bodyPolicyRev int64,
	keyID string,
	keyDigest string,
	snapshotRevision int64,
	retryBody *bufferedRequestBody,
) (modelExtractionResult, *PolicyDecision) {
	deny := func(status int, code, msg, requestedModel string) *PolicyDecision {
		return &PolicyDecision{
			Allowed:        false,
			StatusCode:     status,
			ErrorCode:      code,
			Message:        msg,
			RequestedModel: requestedModel,
			KeyID:          keyID,
			KeyDigest:      keyDigest,
			Revision:       snapshotRevision,
		}
	}

	if r != nil && isTrueWebSocketUpgrade(r) {
		if hasAnyHardQuota {
			// Allow Step 5 (non-model soft quota / coverage holds) to evaluate first;
			// admitGovernedKey enforces 403 governance_ws_unsupported_for_request_quota
			// with full rule metadata before Step 6 traffic admission.
			return modelExtractionResult{}, nil
		}
		return modelExtractionResult{}, deny(
			http.StatusForbidden,
			"model_acl_protocol_unsupported",
			"WebSocket upgrade is not supported under model-scoped policy",
			"",
		)
	}
	if r == nil || !isSafeModelACLPath(r) {
		return modelExtractionResult{}, deny(
			http.StatusForbidden,
			"model_acl_protocol_unsupported",
			"request path is not supported under model-scoped policy",
			"",
		)
	}

	path := r.URL.Path
	if r.Method == http.MethodGet {
		if path == "/v1/models" || path == "/v1beta/models" {
			return modelExtractionResult{isCatalogList: true}, nil
		}
		if matched, model := parseModelDetailGetPath(path); matched {
			canon, reserved, err := canonicalizeRequestModel(model, modelEndpointGeneral, true, s.reservedModelPrefixes)
			if err != nil {
				return modelExtractionResult{}, canonicalModelFailureDecision(err, reserved, model, keyID, keyDigest, snapshotRevision)
			}
			return modelExtractionResult{rawModel: model, canonicalModel: canon, endpoint: modelEndpointGeneral}, nil
		}
		return modelExtractionResult{}, deny(
			http.StatusForbidden,
			"model_acl_protocol_unsupported",
			"request method or path is not supported under model-scoped policy",
			"",
		)
	}

	if r.Method != http.MethodPost {
		return modelExtractionResult{}, deny(
			http.StatusForbidden,
			"model_acl_protocol_unsupported",
			"request method is not supported under model-scoped policy",
			"",
		)
	}

	if matched, model, missing := parseGeminiInferencePath(path); matched {
		if missing {
			return modelExtractionResult{}, deny(
				http.StatusBadRequest,
				"model_required",
				"request path is missing a valid model name",
				"",
			)
		}
		canon, reserved, err := canonicalizeRequestModel(model, modelEndpointGeneral, true, s.reservedModelPrefixes)
		if err != nil {
			return modelExtractionResult{}, canonicalModelFailureDecision(err, reserved, model, keyID, keyDigest, snapshotRevision)
		}
		return modelExtractionResult{rawModel: model, canonicalModel: canon, endpoint: modelEndpointGeneral}, nil
	}

	if !isJSONModelInferencePath(path) {
		return modelExtractionResult{}, deny(
			http.StatusForbidden,
			"model_acl_protocol_unsupported",
			"request path is not supported under model-scoped policy",
			"",
		)
	}

	if hasNonIdentityContentEncoding(r.Header) || !isAcceptableJSONContentType(r.Header) {
		return modelExtractionResult{}, deny(
			http.StatusForbidden,
			"model_acl_protocol_unsupported",
			"request content encoding or media type is not supported under model-scoped policy",
			"",
		)
	}

	if r.Body == nil || r.Body == http.NoBody {
		return modelExtractionResult{}, deny(
			http.StatusBadRequest,
			"model_required",
			"request body must be a JSON object containing a non-empty model field",
			"",
		)
	}

	bodyBytes, d := s.preReadJSONBodyForModel(r, bodyLimit, bodyRuleID, bodyPolicyRev, "", 0, false, keyID, keyDigest, snapshotRevision, retryBody)
	if d != nil {
		return modelExtractionResult{}, d
	}

	model, err := extractTopLevelModelFromJSON(bodyBytes)
	if err != nil {
		return modelExtractionResult{}, deny(
			http.StatusBadRequest,
			"model_required",
			"request body must be a JSON object with a single valid string model field",
			"",
		)
	}

	endpoint := endpointKindForJSONPath(path)
	canon, reserved, err := canonicalizeRequestModel(model, endpoint, true, s.reservedModelPrefixes)
	if err != nil {
		return modelExtractionResult{}, canonicalModelFailureDecision(err, reserved, model, keyID, keyDigest, snapshotRevision)
	}
	return modelExtractionResult{
		rawModel:            model,
		canonicalModel:      canon,
		endpoint:            endpoint,
		bodyAlreadyBuffered: true,
	}, nil
}

func canonicalModelFailureDecision(err error, reserved bool, rawModel, keyID, keyDigest string, snapshotRevision int64) *PolicyDecision {
	if reserved {
		return &PolicyDecision{
			Allowed:        false,
			StatusCode:     http.StatusForbidden,
			ErrorCode:      "model_prefix_reserved",
			Message:        "requested model uses a reserved internal prefix",
			RequestedModel: rawModel,
			KeyID:          keyID,
			KeyDigest:      keyDigest,
			Revision:       snapshotRevision,
		}
	}
	if errors.Is(err, errModelAutoRejected) {
		return &PolicyDecision{
			Allowed:        false,
			StatusCode:     http.StatusForbidden,
			ErrorCode:      "model_not_allowed",
			Message:        "dynamic model alias \"auto\" is not permitted under model-scoped policy",
			RequestedModel: rawModel,
			KeyID:          keyID,
			KeyDigest:      keyDigest,
			Revision:       snapshotRevision,
		}
	}
	return &PolicyDecision{
		Allowed:        false,
		StatusCode:     http.StatusBadRequest,
		ErrorCode:      "model_required",
		Message:        "request contains an invalid model name",
		RequestedModel: rawModel,
		KeyID:          keyID,
		KeyDigest:      keyDigest,
		Revision:       snapshotRevision,
	}
}

func (s *PolicyStore) preReadJSONBodyForModel(
	r *http.Request,
	bodyLimit int64,
	bodyRuleID string,
	bodyPolicyRev int64,
	aclRuleID string,
	aclPolicyRev int64,
	hasACL bool,
	keyID string,
	keyDigest string,
	snapshotRevision int64,
	retryBody *bufferedRequestBody,
) ([]byte, *PolicyDecision) {
	readLimit := maxModelACLPreReadBytes
	bodyLimitActive := false
	if bodyLimit > 0 {
		if bodyLimit <= maxModelACLPreReadCapBytes {
			readLimit = bodyLimit
			bodyLimitActive = true
		} else {
			readLimit = maxModelACLPreReadCapBytes
			bodyLimitActive = false
		}
	}
	if r != nil && r.ContentLength > readLimit && (retryBody == nil || !retryBody.captured) {
		if bodyLimitActive {
			s.recordBodyTooLarge()
			return nil, &PolicyDecision{
				Allowed:        false,
				StatusCode:     http.StatusRequestEntityTooLarge,
				ErrorCode:      "request_body_too_large",
				Message:        "request body exceeds configured limit",
				RuleID:         bodyRuleID,
				PolicyRevision: bodyPolicyRev,
				KeyID:          keyID,
				KeyDigest:      keyDigest,
				Revision:       snapshotRevision,
			}
		}
		if hasACL {
			s.rejectedModelACL.Add(1)
		} else {
			s.recordBodyTooLarge()
		}
		return nil, &PolicyDecision{
			Allowed:        false,
			StatusCode:     http.StatusRequestEntityTooLarge,
			ErrorCode:      "request_body_too_large",
			Message:        "request body exceeds model access inspection limit",
			RuleID:         aclRuleID,
			PolicyRevision: aclPolicyRev,
			KeyID:          keyID,
			KeyDigest:      keyDigest,
			Revision:       snapshotRevision,
		}
	}
	var bodyBytes []byte
	if retryBody != nil && retryBody.captured {
		if int64(len(retryBody.saved)) > readLimit {
			if bodyLimitActive {
				s.recordBodyTooLarge()
				return nil, &PolicyDecision{
					Allowed:        false,
					StatusCode:     http.StatusRequestEntityTooLarge,
					ErrorCode:      "request_body_too_large",
					Message:        "request body exceeds configured limit",
					RuleID:         bodyRuleID,
					PolicyRevision: bodyPolicyRev,
					KeyID:          keyID,
					KeyDigest:      keyDigest,
					Revision:       snapshotRevision,
				}
			}
			if hasACL {
				s.rejectedModelACL.Add(1)
			} else {
				s.recordBodyTooLarge()
			}
			return nil, &PolicyDecision{
				Allowed:        false,
				StatusCode:     http.StatusRequestEntityTooLarge,
				ErrorCode:      "request_body_too_large",
				Message:        "request body exceeds model access inspection limit",
				RuleID:         aclRuleID,
				PolicyRevision: aclPolicyRev,
				KeyID:          keyID,
				KeyDigest:      keyDigest,
				Revision:       snapshotRevision,
			}
		}
		bodyBytes = retryBody.saved
	} else {
		origBody := r.Body
		var err error
		var reservedBytes int64
		reserveDelta := func(delta int64) bool {
			if s.preReadBudget == nil || delta <= 0 {
				return true
			}
			if !s.preReadBudget.tryReserve(keyID, delta) {
				return false
			}
			reservedBytes += delta
			return true
		}
		releaseReserved := func() {
			if s.preReadBudget != nil && reservedBytes > 0 {
				s.preReadBudget.release(keyID, reservedBytes)
				reservedBytes = 0
			}
		}
		bodyBytes, err = readBoundedBodyWithBudget(origBody, readLimit, r.ContentLength, reserveDelta)
		_ = origBody.Close()
		if err != nil {
			releaseReserved()
			if errors.Is(err, errPreReadBudgetExceeded) {
				return nil, &PolicyDecision{
					Allowed:           false,
					StatusCode:        http.StatusTooManyRequests,
					ErrorCode:         "pre_read_memory_budget_exceeded",
					Message:           "in-flight request body inspection memory budget exceeded",
					RetryAfterSeconds: 1,
					KeyID:             keyID,
					KeyDigest:         keyDigest,
					Revision:          snapshotRevision,
				}
			}
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				if bodyLimitActive {
					s.recordBodyTooLarge()
					return nil, &PolicyDecision{
						Allowed:        false,
						StatusCode:     http.StatusRequestEntityTooLarge,
						ErrorCode:      "request_body_too_large",
						Message:        "request body exceeds configured limit",
						RuleID:         bodyRuleID,
						PolicyRevision: bodyPolicyRev,
						KeyID:          keyID,
						KeyDigest:      keyDigest,
						Revision:       snapshotRevision,
					}
				}
				if hasACL {
					s.rejectedModelACL.Add(1)
				} else {
					s.recordBodyTooLarge()
				}
				return nil, &PolicyDecision{
					Allowed:        false,
					StatusCode:     http.StatusRequestEntityTooLarge,
					ErrorCode:      "request_body_too_large",
					Message:        "request body exceeds model access inspection limit",
					RuleID:         aclRuleID,
					PolicyRevision: aclPolicyRev,
					KeyID:          keyID,
					KeyDigest:      keyDigest,
					Revision:       snapshotRevision,
				}
			}
			if hasACL {
				s.rejectedModelACL.Add(1)
			}
			return nil, &PolicyDecision{
				Allowed:        false,
				StatusCode:     http.StatusBadRequest,
				ErrorCode:      "model_required",
				Message:        "failed to read request body for model validation",
				RuleID:         aclRuleID,
				PolicyRevision: aclPolicyRev,
				KeyID:          keyID,
				KeyDigest:      keyDigest,
				Revision:       snapshotRevision,
			}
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
							s.preReadBudget.release(keyID, amt)
						}
					})
				})
			}
		} else {
			releaseReserved()
		}
	}
	// Replay the exact read bytes verbatim on r.Body without extra copying.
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
	return bodyBytes, nil
}

func (s *PolicyStore) checkModelAllowedDecision(
	acl *compiledModelAccess,
	model string,
	endpoint modelEndpointKind,
	keyID string,
	keyDigest string,
	snapshotRevision int64,
) *PolicyDecision {
	allowed, reserved := acl.allowsModelForEndpoint(model, endpoint, s.reservedModelPrefixes)
	if allowed {
		return nil
	}
	s.rejectedModelACL.Add(1)
	if reserved {
		return &PolicyDecision{
			Allowed:        false,
			StatusCode:     http.StatusForbidden,
			ErrorCode:      "model_prefix_reserved",
			Message:        "requested model uses a reserved internal prefix",
			RuleID:         acl.ruleID,
			PolicyRevision: acl.policyRevision,
			RequestedModel: model,
			KeyID:          keyID,
			KeyDigest:      keyDigest,
			Revision:       snapshotRevision,
		}
	}
	return &PolicyDecision{
		Allowed:        false,
		StatusCode:     http.StatusForbidden,
		ErrorCode:      "model_not_allowed",
		Message:        "requested model is not permitted by policy",
		RuleID:         acl.ruleID,
		PolicyRevision: acl.policyRevision,
		RequestedModel: model,
		KeyID:          keyID,
		KeyDigest:      keyDigest,
		Revision:       snapshotRevision,
	}
}

// extractTopLevelModelFromJSON extracts the single top-level string "model"
// field from a JSON object without decoding or allocating memory for sibling
// values such as large "messages" payloads. Duplicate top-level "model" keys,
// non-string values, non-object documents, and trailing tokens are rejected.
func extractTopLevelModelFromJSON(data []byte) (string, error) {
	sc := jsonModelScanner{data: data}
	sc.skipWS()
	if sc.pos >= len(sc.data) || sc.data[sc.pos] != '{' {
		return "", errors.New("expected top-level JSON object")
	}
	sc.pos++
	sc.skipWS()

	var model string
	var seenModel bool
	if sc.pos < len(sc.data) && sc.data[sc.pos] == '}' {
		sc.pos++
	} else {
		for {
			keyStart, keyEnd, keyHasEsc, err := sc.scanString()
			if err != nil {
				return "", err
			}
			sc.skipWS()
			if sc.pos >= len(sc.data) || sc.data[sc.pos] != ':' {
				return "", errors.New("expected ':' after JSON object key")
			}
			sc.pos++
			sc.skipWS()

			isModel, isFoldedModel, err := classifyTopLevelModelKey(sc.data[keyStart:keyEnd], keyHasEsc)
			if err != nil {
				return "", err
			}
			if isFoldedModel {
				return "", errors.New("ambiguous case-folded top-level model field")
			}
			if isModel {
				if seenModel {
					return "", errors.New("duplicate top-level model field")
				}
				seenModel = true
				if sc.pos >= len(sc.data) || sc.data[sc.pos] != '"' {
					return "", errors.New("model field must be a string")
				}
				valStart, valEnd, valHasEsc, err := sc.scanString()
				if err != nil {
					return "", err
				}
				if valHasEsc {
					if err := json.Unmarshal(sc.data[valStart:valEnd], &model); err != nil {
						return "", err
					}
				} else {
					model = string(sc.data[valStart+1 : valEnd-1])
				}
			} else {
				if err := sc.skipValue(1); err != nil {
					return "", err
				}
			}

			sc.skipWS()
			if sc.pos >= len(sc.data) {
				return "", errors.New("unexpected end of JSON object")
			}
			switch sc.data[sc.pos] {
			case ',':
				sc.pos++
				sc.skipWS()
				continue
			case '}':
				sc.pos++
			default:
				return "", errors.New("expected ',' or '}' in JSON object")
			}
			break
		}
	}

	sc.skipWS()
	if sc.pos != len(sc.data) {
		return "", errors.New("unexpected trailing JSON data")
	}
	if !seenModel || !isValidModelName(model) {
		return "", errors.New("missing or invalid model field")
	}
	return model, nil
}

func classifyTopLevelModelKey(rawToken []byte, hasEsc bool) (exactModel bool, foldedModel bool, err error) {
	if !hasEsc {
		inner := rawToken[1 : len(rawToken)-1]
		if len(inner) != 5 {
			return false, false, nil
		}
		if inner[0] == 'm' && inner[1] == 'o' && inner[2] == 'd' && inner[3] == 'e' && inner[4] == 'l' {
			return true, false, nil
		}
		if (inner[0]|0x20) == 'm' && (inner[1]|0x20) == 'o' && (inner[2]|0x20) == 'd' && (inner[3]|0x20) == 'e' && (inner[4]|0x20) == 'l' {
			return false, true, nil
		}
		return false, false, nil
	}
	var key string
	if err := json.Unmarshal(rawToken, &key); err != nil {
		return false, false, err
	}
	if strings.EqualFold(key, "model") {
		if key == "model" {
			return true, false, nil
		}
		return false, true, nil
	}
	return false, false, nil
}

type jsonModelScanner struct {
	data []byte
	pos  int
}

func (s *jsonModelScanner) skipWS() {
	for s.pos < len(s.data) {
		switch s.data[s.pos] {
		case ' ', '\t', '\r', '\n':
			s.pos++
		default:
			return
		}
	}
}

func isJSONHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func (s *jsonModelScanner) scanString() (start, end int, hasEsc bool, err error) {
	if s.pos >= len(s.data) || s.data[s.pos] != '"' {
		return 0, 0, false, errors.New("expected JSON string")
	}
	start = s.pos
	s.pos++
	data := s.data
	n := len(data)
	for s.pos < n {
		b := data[s.pos]
		if b >= 0x20 && b < 0x80 && b != '"' && b != '\\' {
			s.pos++
			continue
		}
		if b == '"' {
			s.pos++
			return start, s.pos, hasEsc, nil
		}
		if b == '\\' {
			hasEsc = true
			s.pos++
			if s.pos >= n {
				return 0, 0, false, errors.New("unterminated JSON string escape")
			}
			switch data[s.pos] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				s.pos++
			case 'u':
				if s.pos+4 >= n ||
					!isJSONHexDigit(data[s.pos+1]) ||
					!isJSONHexDigit(data[s.pos+2]) ||
					!isJSONHexDigit(data[s.pos+3]) ||
					!isJSONHexDigit(data[s.pos+4]) {
					return 0, 0, false, errors.New("invalid JSON unicode escape")
				}
				s.pos += 5
			default:
				return 0, 0, false, errors.New("invalid JSON escape sequence")
			}
			continue
		}
		if b < 0x20 {
			return 0, 0, false, errors.New("unescaped control character in JSON string")
		}
		r, size := utf8.DecodeRune(data[s.pos:])
		if r == utf8.RuneError && size == 1 {
			return 0, 0, false, errors.New("invalid UTF-8 in JSON string")
		}
		s.pos += size
	}
	return 0, 0, false, errors.New("unterminated JSON string")
}

func (s *jsonModelScanner) skipValue(depth int) error {
	if depth > maxJSONSkipDepth {
		return errors.New("JSON nesting depth exceeded")
	}
	if s.pos >= len(s.data) {
		return errors.New("unexpected end of JSON value")
	}
	switch s.data[s.pos] {
	case '"':
		_, _, _, err := s.scanString()
		return err
	case '{':
		s.pos++
		s.skipWS()
		if s.pos < len(s.data) && s.data[s.pos] == '}' {
			s.pos++
			return nil
		}
		for {
			if _, _, _, err := s.scanString(); err != nil {
				return err
			}
			s.skipWS()
			if s.pos >= len(s.data) || s.data[s.pos] != ':' {
				return errors.New("expected ':' in JSON object")
			}
			s.pos++
			s.skipWS()
			if err := s.skipValue(depth + 1); err != nil {
				return err
			}
			s.skipWS()
			if s.pos >= len(s.data) {
				return errors.New("unterminated JSON object")
			}
			if s.data[s.pos] == ',' {
				s.pos++
				s.skipWS()
				continue
			}
			if s.data[s.pos] == '}' {
				s.pos++
				return nil
			}
			return errors.New("expected ',' or '}' in JSON object")
		}
	case '[':
		s.pos++
		s.skipWS()
		if s.pos < len(s.data) && s.data[s.pos] == ']' {
			s.pos++
			return nil
		}
		for {
			if err := s.skipValue(depth + 1); err != nil {
				return err
			}
			s.skipWS()
			if s.pos >= len(s.data) {
				return errors.New("unterminated JSON array")
			}
			if s.data[s.pos] == ',' {
				s.pos++
				s.skipWS()
				continue
			}
			if s.data[s.pos] == ']' {
				s.pos++
				return nil
			}
			return errors.New("expected ',' or ']' in JSON array")
		}
	case 't':
		if s.pos+4 <= len(s.data) && string(s.data[s.pos:s.pos+4]) == "true" {
			s.pos += 4
			return nil
		}
		return errors.New("invalid JSON literal")
	case 'f':
		if s.pos+5 <= len(s.data) && string(s.data[s.pos:s.pos+5]) == "false" {
			s.pos += 5
			return nil
		}
		return errors.New("invalid JSON literal")
	case 'n':
		if s.pos+4 <= len(s.data) && string(s.data[s.pos:s.pos+4]) == "null" {
			s.pos += 4
			return nil
		}
		return errors.New("invalid JSON literal")
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		return s.skipNumber()
	default:
		return errors.New("unexpected JSON token")
	}
}

func (s *jsonModelScanner) skipNumber() error {
	data := s.data
	n := len(data)
	if s.pos < n && data[s.pos] == '-' {
		s.pos++
	}
	if s.pos >= n {
		return errors.New("invalid JSON number")
	}
	if data[s.pos] == '0' {
		s.pos++
	} else if data[s.pos] >= '1' && data[s.pos] <= '9' {
		s.pos++
		for s.pos < n && data[s.pos] >= '0' && data[s.pos] <= '9' {
			s.pos++
		}
	} else {
		return errors.New("invalid JSON number")
	}
	if s.pos < n && data[s.pos] == '.' {
		s.pos++
		if s.pos >= n || data[s.pos] < '0' || data[s.pos] > '9' {
			return errors.New("invalid JSON fraction")
		}
		for s.pos < n && data[s.pos] >= '0' && data[s.pos] <= '9' {
			s.pos++
		}
	}
	if s.pos < n && (data[s.pos] == 'e' || data[s.pos] == 'E') {
		s.pos++
		if s.pos < n && (data[s.pos] == '+' || data[s.pos] == '-') {
			s.pos++
		}
		if s.pos >= n || data[s.pos] < '0' || data[s.pos] > '9' {
			return errors.New("invalid JSON exponent")
		}
		for s.pos < n && data[s.pos] >= '0' && data[s.pos] <= '9' {
			s.pos++
		}
	}
	return nil
}

type modelListKind uint8

const (
	modelListKindOpenAI modelListKind = iota + 1
	modelListKindGemini
)

type modelListFilterContextKey struct{}

type modelListFilterConfig struct {
	kind             modelListKind
	acl              *compiledModelAccess
	reservedPrefixes []string
}

func modelListFilterFromContext(ctx context.Context) *modelListFilterConfig {
	if ctx == nil {
		return nil
	}
	f, _ := ctx.Value(modelListFilterContextKey{}).(*modelListFilterConfig)
	return f
}

func (f *modelListFilterConfig) allowsModel(model string) bool {
	allowed, _ := f.acl.allowsModel(model, f.reservedPrefixes)
	return allowed
}

func (f *modelListFilterConfig) filterResponse(res *http.Response) error {
	if f == nil || res == nil || res.Body == nil {
		return fmt.Errorf("%w: missing response body", errModelListFilterFailed)
	}
	rawBody, err := readModelListResponseBody(res)
	if err != nil {
		return fmt.Errorf("%w: %v", errModelListFilterFailed, err)
	}

	filtered, err := f.filterJSONPayload(rawBody)
	if err != nil {
		return fmt.Errorf("%w: %v", errModelListFilterFailed, err)
	}

	res.Body = io.NopCloser(bytes.NewReader(filtered))
	res.ContentLength = int64(len(filtered))
	res.Header.Set("Content-Length", strconv.Itoa(len(filtered)))
	res.Header.Del("Content-Encoding")
	res.Header.Del("Transfer-Encoding")
	res.Header.Del("ETag")
	if strings.TrimSpace(res.Header.Get("Content-Type")) == "" {
		res.Header.Set("Content-Type", "application/json")
	}
	return nil
}

func readModelListResponseBody(res *http.Response) ([]byte, error) {
	origBody := res.Body
	defer origBody.Close()

	ce := strings.TrimSpace(res.Header.Get("Content-Encoding"))
	var reader io.Reader = origBody
	if ce != "" && !strings.EqualFold(ce, "identity") {
		if !strings.EqualFold(ce, "gzip") {
			return nil, fmt.Errorf("unsupported Content-Encoding %q", ce)
		}
		gz, err := gzip.NewReader(origBody)
		if err != nil {
			return nil, fmt.Errorf("open gzip stream: %w", err)
		}
		defer gz.Close()
		reader = gz
	}

	data, err := io.ReadAll(io.LimitReader(reader, maxModelListResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxModelListResponseBytes {
		return nil, fmt.Errorf("model list response exceeds maximum %d bytes", maxModelListResponseBytes)
	}
	return data, nil
}

func (f *modelListFilterConfig) filterJSONPayload(raw []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var root map[string]json.RawMessage
	if err := dec.Decode(&root); err != nil {
		return nil, fmt.Errorf("decode model list object: %w", err)
	}
	if root == nil {
		return nil, errors.New("model list payload must be a JSON object")
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, errors.New("unexpected trailing JSON data in model list")
	}

	switch f.kind {
	case modelListKindOpenAI:
		rawData, hasData := root["data"]
		rawModels, hasModels := root["models"]
		if !hasData && !hasModels {
			return nil, errors.New("OpenAI model list missing data array")
		}
		if hasData {
			filteredData, survivingIDs, err := f.filterOpenAIArray(rawData)
			if err != nil {
				return nil, err
			}
			root["data"] = filteredData
			if _, hasFirst := root["first_id"]; hasFirst {
				if len(survivingIDs) > 0 {
					firstRaw, err := json.Marshal(survivingIDs[0])
					if err != nil {
						return nil, err
					}
					root["first_id"] = firstRaw
				} else {
					root["first_id"] = json.RawMessage(`""`)
				}
			}
			if _, hasLast := root["last_id"]; hasLast {
				if len(survivingIDs) > 0 {
					lastRaw, err := json.Marshal(survivingIDs[len(survivingIDs)-1])
					if err != nil {
						return nil, err
					}
					root["last_id"] = lastRaw
				} else {
					root["last_id"] = json.RawMessage(`""`)
				}
			}
		}
		if hasModels {
			filteredModels, err := f.filterFlexibleModelsArray(rawModels)
			if err != nil {
				return nil, err
			}
			root["models"] = filteredModels
		}
	case modelListKindGemini:
		rawModels, hasModels := root["models"]
		if !hasModels {
			return nil, errors.New("Gemini model list missing models array")
		}
		filteredModels, err := f.filterGeminiArray(rawModels)
		if err != nil {
			return nil, err
		}
		root["models"] = filteredModels
	default:
		return nil, errors.New("unknown model list filter kind")
	}

	out, err := json.Marshal(root)
	if err != nil {
		return nil, fmt.Errorf("encode filtered model list: %w", err)
	}
	return out, nil
}

func decodeStrictJSONArray(raw json.RawMessage) ([]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, errors.New("expected JSON array")
	}
	var items []json.RawMessage
	if err := json.Unmarshal(trimmed, &items); err != nil {
		return nil, err
	}
	if items == nil {
		return nil, errors.New("expected non-null JSON array")
	}
	return items, nil
}

func extractRequiredObjectStringField(raw json.RawMessage, field string) (string, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return "", errors.New("model list element must be a JSON object")
	}
	valRaw, ok := obj[field]
	if !ok {
		return "", fmt.Errorf("model list element missing %q field", field)
	}
	var val string
	if err := json.Unmarshal(valRaw, &val); err != nil || val == "" {
		return "", fmt.Errorf("model list element has invalid %q field", field)
	}
	return val, nil
}

func (f *modelListFilterConfig) filterOpenAIArray(raw json.RawMessage) (json.RawMessage, []string, error) {
	items, err := decodeStrictJSONArray(raw)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid OpenAI data array: %w", err)
	}
	kept := make([]json.RawMessage, 0, len(items))
	survivingIDs := make([]string, 0, len(items))
	for _, item := range items {
		id, err := extractRequiredObjectStringField(item, "id")
		if err != nil {
			return nil, nil, err
		}
		if f.allowsModel(id) {
			kept = append(kept, item)
			survivingIDs = append(survivingIDs, id)
		}
	}
	encoded, err := json.Marshal(kept)
	if err != nil {
		return nil, nil, err
	}
	return encoded, survivingIDs, nil
}

func (f *modelListFilterConfig) filterFlexibleModelsArray(raw json.RawMessage) (json.RawMessage, error) {
	items, err := decodeStrictJSONArray(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid models array: %w", err)
	}
	kept := make([]json.RawMessage, 0, len(items))
	for _, item := range items {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(item, &obj); err != nil || obj == nil {
			return nil, errors.New("model list element must be a JSON object")
		}
		var id string
		for _, field := range []string{"id", "slug", "name"} {
			if valRaw, ok := obj[field]; ok {
				var s string
				if err := json.Unmarshal(valRaw, &s); err == nil && s != "" {
					if field == "name" {
						s = stripLeadingModelsPrefixes(s)
					}
					id = s
					break
				}
			}
		}
		if id == "" {
			return nil, errors.New("model list element missing model identifier")
		}
		if f.allowsModel(id) {
			kept = append(kept, item)
		}
	}
	return json.Marshal(kept)
}

func (f *modelListFilterConfig) filterGeminiArray(raw json.RawMessage) (json.RawMessage, error) {
	items, err := decodeStrictJSONArray(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid Gemini models array: %w", err)
	}
	kept := make([]json.RawMessage, 0, len(items))
	for _, item := range items {
		name, err := extractRequiredObjectStringField(item, "name")
		if err != nil {
			return nil, err
		}
		modelID := stripLeadingModelsPrefixes(name)
		if modelID == "" {
			return nil, errors.New("Gemini model entry has empty model id")
		}
		if f.allowsModel(modelID) {
			kept = append(kept, item)
		}
	}
	return json.Marshal(kept)
}
