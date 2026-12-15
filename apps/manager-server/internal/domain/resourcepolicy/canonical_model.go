package resourcepolicy

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxModelSelectorLength bounds canonical entry requested model strings.
	MaxModelSelectorLength = 128

	claudeCloakedModelPrefix = "claude-fable-5-dd-"
	reservedModelPrefixCPAMP = "cpamp/"
)

// CanonicalizeRequestedModel normalizes a requested model string to its
// canonical CPA-aligned entry requested model form:
//   - trim outer whitespace, reject empty / invalid UTF-8 / control chars
//   - strip one trailing thinking suffix `(...)`
//   - decode Claude cloaked prefix `claude-fable-5-dd-<reversed>`
//   - lowercase
//   - strip repeated `models/` prefix
//   - normalize CPA image and speech model aliases
//   - reject `"auto"` and reserved `cpamp/` prefixes
//   - enforce max 128 bytes length
func CanonicalizeRequestedModel(raw string) (string, error) {
	if !utf8.ValidString(raw) || hasControlRune(raw) {
		return "", fmt.Errorf("%w: model contains invalid UTF-8 or control characters", ErrInvalidPolicy)
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("%w: model must not be empty", ErrInvalidPolicy)
	}
	if len(trimmed) > MaxModelSelectorLength {
		return "", fmt.Errorf("%w: model length %d exceeds %d", ErrInvalidPolicy, len(trimmed), MaxModelSelectorLength)
	}
	if strings.Contains(trimmed, "//") || strings.Contains(trimmed, "\\") {
		return "", fmt.Errorf("%w: model %q has invalid path separator", ErrInvalidPolicy, raw)
	}
	if matchesReservedModelName(trimmed) {
		return "", fmt.Errorf("%w: reserved or dynamic model %q is not allowed", ErrInvalidPolicy, trimmed)
	}

	base, hadSuffix, ok := stripSingleThinkingSuffix(trimmed)
	if !ok {
		return "", fmt.Errorf("%w: invalid model thinking suffix in %q", ErrInvalidPolicy, trimmed)
	}
	cur := base
	if hadSuffix {
		if _, stillHasSuffix, suffixValid := stripSingleThinkingSuffix(cur); !suffixValid || stillHasSuffix {
			return "", fmt.Errorf("%w: nested or multiple thinking suffixes in %q", ErrInvalidPolicy, trimmed)
		}
		if matchesReservedModelName(cur) {
			return "", fmt.Errorf("%w: reserved or dynamic model %q is not allowed", ErrInvalidPolicy, trimmed)
		}
	}

	if hasClaudeCloakedPrefix(cur) {
		decoded, ok := decodeClaudeCloakedModel(cur)
		if !ok {
			return "", fmt.Errorf("%w: invalid cloaked model %q", ErrInvalidPolicy, trimmed)
		}
		cur = decoded
	}

	if !utf8.ValidString(cur) || hasControlRune(cur) || hasSpaceRune(cur) {
		return "", fmt.Errorf("%w: model %q is invalid after normalization", ErrInvalidPolicy, raw)
	}
	if matchesReservedModelName(cur) {
		return "", fmt.Errorf("%w: reserved or dynamic model %q is not allowed", ErrInvalidPolicy, raw)
	}

	cur = strings.ToLower(cur)
	cur = stripLeadingModelsPrefixes(cur)
	if cur == "" {
		return "", fmt.Errorf("%w: model %q resolves to empty", ErrInvalidPolicy, raw)
	}
	if matchesReservedModelName(cur) {
		return "", fmt.Errorf("%w: reserved or dynamic model %q is not allowed", ErrInvalidPolicy, raw)
	}
	if strings.HasPrefix(cur, "/") || strings.HasSuffix(cur, "/") || strings.Contains(cur, "//") || strings.Contains(cur, "\\") {
		return "", fmt.Errorf("%w: model %q has invalid path separator", ErrInvalidPolicy, raw)
	}

	if idx := strings.LastIndexByte(cur, '/'); idx >= 0 {
		prefixPart := cur[:idx]
		basePart := cur[idx+1:]
		if prefixPart == "" || basePart == "" || strings.TrimSpace(prefixPart) != prefixPart || strings.TrimSpace(basePart) != basePart {
			return "", fmt.Errorf("%w: model %q has invalid qualified name", ErrInvalidPolicy, raw)
		}
		if basePart == "auto" {
			return "", fmt.Errorf("%w: reserved or dynamic model %q is not allowed", ErrInvalidPolicy, raw)
		}
		if isCPAImagesAliasBase(basePart) {
			cur = basePart
		} else if (prefixPart == "xai" || prefixPart == "x-ai" || prefixPart == "grok") && isSpeechModelAliasInput(basePart) {
			norm, speechOK := normalizeSpeechAliasBase(basePart)
			if !speechOK {
				return "", fmt.Errorf("%w: invalid speech model %q", ErrInvalidPolicy, raw)
			}
			cur = norm
		}
	} else if isSpeechModelAliasInput(cur) {
		norm, speechOK := normalizeSpeechAliasBase(cur)
		if !speechOK {
			return "", fmt.Errorf("%w: invalid speech model %q", ErrInvalidPolicy, raw)
		}
		cur = norm
	}

	if cur == "" || matchesReservedModelName(cur) {
		return "", fmt.Errorf("%w: reserved or dynamic model %q is not allowed", ErrInvalidPolicy, raw)
	}
	if len(cur) > MaxModelSelectorLength {
		return "", fmt.Errorf("%w: canonical model length %d exceeds %d", ErrInvalidPolicy, len(cur), MaxModelSelectorLength)
	}
	return cur, nil
}

func hasControlRune(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func hasSpaceRune(s string) bool {
	for _, r := range s {
		if unicode.IsSpace(r) {
			return true
		}
	}
	return false
}

func matchesReservedModelName(m string) bool {
	lower := strings.ToLower(strings.TrimSpace(m))
	return lower == "auto" || strings.HasPrefix(lower, reservedModelPrefixCPAMP)
}

func stripSingleThinkingSuffix(s string) (base string, hadSuffix bool, ok bool) {
	if s == "" {
		return "", false, false
	}
	lastOpen := strings.LastIndex(s, "(")
	if lastOpen == -1 || !strings.HasSuffix(s, ")") {
		return s, false, true
	}
	base = strings.TrimSpace(s[:lastOpen])
	if base == "" {
		return "", false, false
	}
	return base, true, true
}

func hasClaudeCloakedPrefix(m string) bool {
	return len(m) >= len(claudeCloakedModelPrefix) && strings.EqualFold(m[:len(claudeCloakedModelPrefix)], claudeCloakedModelPrefix)
}

func decodeClaudeCloakedModel(m string) (string, bool) {
	if !hasClaudeCloakedPrefix(m) {
		return m, true
	}
	encoded := m[len(claudeCloakedModelPrefix):]
	if encoded == "" {
		return "", false
	}
	runes := []rune(encoded)
	for i, j := 0, len(runes)-1; i < j; i, j = i+1, j-1 {
		runes[i], runes[j] = runes[j], runes[i]
	}
	uncloaked := string(runes)
	if !utf8.ValidString(uncloaked) || hasControlRune(uncloaked) {
		return "", false
	}
	if strings.Contains(uncloaked, "//") || strings.Contains(uncloaked, "\\") {
		return "", false
	}
	if matchesReservedModelName(uncloaked) {
		return "", false
	}
	innerBase, hadInner, validInner := stripSingleThinkingSuffix(uncloaked)
	if !validInner {
		return "", false
	}
	if !hadInner && strings.TrimSpace(uncloaked) != uncloaked {
		return "", false
	}
	if hasSpaceRune(innerBase) {
		return "", false
	}
	if hasClaudeCloakedPrefix(innerBase) {
		return "", false
	}
	if _, stillHasSuffix, suffixValid := stripSingleThinkingSuffix(innerBase); !suffixValid || stillHasSuffix {
		return "", false
	}
	if matchesReservedModelName(innerBase) {
		return "", false
	}
	return innerBase, true
}

func stripLeadingModelsPrefixes(m string) string {
	for strings.HasPrefix(m, "models/") {
		m = m[len("models/"):]
	}
	return m
}

func isCPAImagesAliasBase(base string) bool {
	switch base {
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

func isSpeechModelAliasInput(base string) bool {
	switch base {
	case "auto", "tts-1", "tts-1-hd", "gpt-4o-mini-tts", "grok-tts", "grok-voice-tts-1.0":
		return true
	default:
		return false
	}
}

func normalizeSpeechAliasBase(base string) (string, bool) {
	switch base {
	case "auto":
		return "", false
	case "tts-1", "tts-1-hd", "gpt-4o-mini-tts", "grok-tts":
		return "grok-tts", true
	case "grok-voice-tts-1.0":
		return "grok-voice-tts-1.0", true
	default:
		return base, true
	}
}
