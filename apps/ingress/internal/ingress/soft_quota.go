package ingress

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	SoftQuotaStateBlocked         = "blocked"
	SoftQuotaStateCoverageBlocked = "coverage_blocked"

	QuotaMetricToken   = "token"
	QuotaMetricRequest = "request"

	CoverageStatusComplete    = "complete"
	CoverageStatusIncomplete  = "incomplete"
	CoverageStatusUnknown     = "unknown"
	CoverageStatusUnavailable = "unavailable"
)

// SoftQuotaHoldSpec describes a Manager-projected soft or coverage quota hold.
type SoftQuotaHoldSpec struct {
	RuleID         string `json:"ruleId"`
	Metric         string `json:"metric"`
	ModelSelector  string `json:"modelSelector,omitempty"`
	State          string `json:"state"`
	Reason         string `json:"reason"`
	CoverageStatus string `json:"coverageStatus"`
	Limit          int64  `json:"limit"`
	Used           int64  `json:"used,omitempty"`
	WindowStartMs  int64  `json:"windowStartMs,omitempty"`
	WindowEndMs    int64  `json:"windowEndMs,omitempty"`
	ResumesAtMs    int64  `json:"resumesAtMs,omitempty"`
}

// KeySoftQuotaSpec defines the Manager-projected soft quota holds for a key.
type KeySoftQuotaSpec struct {
	PolicyID       string              `json:"policyId"`
	PolicyRevision int64               `json:"policyRevision"`
	Holds          []SoftQuotaHoldSpec `json:"holds,omitempty"`
}

type compiledSoftQuotaHold struct {
	spec SoftQuotaHoldSpec
}

type compiledKeySoftQuota struct {
	policyID       string
	policyRevision int64
	holds          []compiledSoftQuotaHold
	hasModelScoped bool
}

func cloneSoftQuotaHoldSpecs(src []SoftQuotaHoldSpec) []SoftQuotaHoldSpec {
	if src == nil {
		return nil
	}
	return slices.Clone(src)
}

func cloneKeySoftQuotaSpec(src *KeySoftQuotaSpec) *KeySoftQuotaSpec {
	if src == nil {
		return nil
	}
	cp := *src
	cp.Holds = cloneSoftQuotaHoldSpecs(src.Holds)
	return &cp
}

func isValidHoldReason(reason string) bool {
	if !utf8.ValidString(reason) {
		return false
	}
	for _, r := range reason {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func validateAndCompileSoftQuotaHoldList(scopeDesc string, raw []SoftQuotaHoldSpec) ([]SoftQuotaHoldSpec, []compiledSoftQuotaHold, bool, error) {
	if len(raw) > MaxRequestQuotaRules {
		return nil, nil, false, fmt.Errorf("%s softQuota count %d exceeds maximum %d", scopeDesc, len(raw), MaxRequestQuotaRules)
	}
	if len(raw) == 0 {
		return nil, nil, false, nil
	}

	seenRules := make(map[string]struct{}, len(raw))
	normSpecs := make([]SoftQuotaHoldSpec, len(raw))
	compiled := make([]compiledSoftQuotaHold, len(raw))
	hasModelScoped := false

	for i, h := range raw {
		if !isValidRuleID(h.RuleID) {
			return nil, nil, false, fmt.Errorf("%s softQuota[%d] has invalid ruleId %q", scopeDesc, i, h.RuleID)
		}
		if _, dup := seenRules[h.RuleID]; dup {
			return nil, nil, false, fmt.Errorf("%s softQuota has duplicate ruleId %q", scopeDesc, h.RuleID)
		}
		seenRules[h.RuleID] = struct{}{}

		metric := strings.ToLower(strings.TrimSpace(h.Metric))
		if metric != QuotaMetricToken && metric != QuotaMetricRequest {
			return nil, nil, false, fmt.Errorf("%s softQuota[%d] has invalid metric %q", scopeDesc, i, h.Metric)
		}

		state := strings.ToLower(strings.TrimSpace(h.State))
		if state != SoftQuotaStateBlocked && state != SoftQuotaStateCoverageBlocked {
			return nil, nil, false, fmt.Errorf("%s softQuota[%d] has invalid state %q", scopeDesc, i, h.State)
		}

		coverageStatus := strings.ToLower(strings.TrimSpace(h.CoverageStatus))
		switch coverageStatus {
		case CoverageStatusComplete, CoverageStatusIncomplete, CoverageStatusUnknown, CoverageStatusUnavailable:
		default:
			return nil, nil, false, fmt.Errorf("%s softQuota[%d] has invalid coverageStatus %q", scopeDesc, i, h.CoverageStatus)
		}

		if !isValidHoldReason(h.Reason) {
			return nil, nil, false, fmt.Errorf("%s softQuota[%d] has invalid reason", scopeDesc, i)
		}

		var canonicalModel string
		if strings.TrimSpace(h.ModelSelector) != "" {
			cm, err := CanonicalizeRequestedModel(h.ModelSelector)
			if err != nil {
				return nil, nil, false, fmt.Errorf("%s softQuota[%d] modelSelector %q: %w", scopeDesc, i, h.ModelSelector, err)
			}
			canonicalModel = cm
			hasModelScoped = true
		}

		if h.Limit < 0 || h.Used < 0 || h.WindowStartMs < 0 || h.WindowEndMs < 0 || h.ResumesAtMs < 0 {
			return nil, nil, false, fmt.Errorf("%s softQuota[%d] contains negative counters or timestamps", scopeDesc, i)
		}
		if h.WindowEndMs > 0 && h.WindowStartMs > h.WindowEndMs {
			return nil, nil, false, fmt.Errorf("%s softQuota[%d] has windowStartMs > windowEndMs", scopeDesc, i)
		}

		switch state {
		case SoftQuotaStateCoverageBlocked:
			if h.ResumesAtMs != 0 {
				return nil, nil, false, fmt.Errorf("%s softQuota[%d] coverage_blocked hold must have resumesAtMs == 0", scopeDesc, i)
			}
		case SoftQuotaStateBlocked:
			switch coverageStatus {
			case CoverageStatusComplete:
			case CoverageStatusIncomplete, CoverageStatusUnknown, CoverageStatusUnavailable:
				if h.Used < h.Limit || h.ResumesAtMs != 0 {
					return nil, nil, false, fmt.Errorf("%s softQuota[%d] non-complete blocked hold requires used >= limit and resumesAtMs == 0", scopeDesc, i)
				}
			default:
				return nil, nil, false, fmt.Errorf("%s softQuota[%d] blocked hold has unsupported coverageStatus %q", scopeDesc, i, h.CoverageStatus)
			}
		}

		norm := h
		norm.Metric = metric
		norm.State = state
		norm.CoverageStatus = coverageStatus
		norm.ModelSelector = canonicalModel
		normSpecs[i] = norm
		compiled[i] = compiledSoftQuotaHold{spec: norm}
	}

	return normSpecs, compiled, hasModelScoped, nil
}

func validateAndCompileKeySoftQuota(keyID string, raw *KeySoftQuotaSpec) (*KeySoftQuotaSpec, *compiledKeySoftQuota, error) {
	if raw == nil {
		return nil, nil, nil
	}
	policyID := strings.TrimSpace(raw.PolicyID)
	if !isValidPolicyIDField(policyID) {
		return nil, nil, fmt.Errorf("policy snapshot key %q softQuota missing valid policyId", keyID)
	}
	if raw.PolicyRevision < 0 {
		return nil, nil, fmt.Errorf("policy snapshot key %q softQuota has negative policyRevision %d", keyID, raw.PolicyRevision)
	}
	normHolds, compiledHolds, hasModelScoped, err := validateAndCompileSoftQuotaHoldList(
		fmt.Sprintf("policy snapshot key %q", keyID),
		raw.Holds,
	)
	if err != nil {
		return nil, nil, err
	}
	if normHolds == nil {
		normHolds = []SoftQuotaHoldSpec{}
	}
	return &KeySoftQuotaSpec{
		PolicyID:       policyID,
		PolicyRevision: raw.PolicyRevision,
		Holds:          normHolds,
	}, &compiledKeySoftQuota{
		policyID:       policyID,
		policyRevision: raw.PolicyRevision,
		holds:          compiledHolds,
		hasModelScoped: hasModelScoped,
	}, nil
}

func isSoftQuotaHoldBlockingAt(h SoftQuotaHoldSpec, _ int64) bool {
	switch h.State {
	case SoftQuotaStateCoverageBlocked:
		return true
	case SoftQuotaStateBlocked:
		// Never locally auto-clear a soft quota hold solely because ResumesAtMs
		// elapsed on a stale snapshot: Manager remains authoritative and must
		// publish a refreshed snapshot with the hold cleared.
		return true
	default:
		return true
	}
}

func hasBlockingSoftHoldForHTTPRequestAt(ck *compiledKey, canonicalModel string, isCatalogList bool, nowMs int64) bool {
	if ck == nil {
		return false
	}
	checkHolds := func(holds []compiledSoftQuotaHold) bool {
		for _, ch := range holds {
			h := ch.spec
			if !isSoftQuotaHoldBlockingAt(h, nowMs) {
				continue
			}
			if h.ModelSelector == "" {
				return true
			}
			if canonicalModel != "" {
				if canonicalModel == h.ModelSelector {
					return true
				}
				continue
			}
			if !isCatalogList {
				return true
			}
		}
		return false
	}
	if ck.softQuota != nil && checkHolds(ck.softQuota.holds) {
		return true
	}
	for _, pool := range ck.pools {
		if checkHolds(pool.softQuota) {
			return true
		}
	}
	return false
}

func hasElapsedSoftHoldResumeAt(compiled *compiledPolicySnapshot, nowMs int64) bool {
	if compiled == nil {
		return false
	}
	hasElapsed := func(holds []compiledSoftQuotaHold) bool {
		for _, ch := range holds {
			h := ch.spec
			if h.State == SoftQuotaStateBlocked && h.ResumesAtMs > 0 && nowMs >= h.ResumesAtMs {
				return true
			}
		}
		return false
	}
	for _, pool := range compiled.poolsByID {
		if hasElapsed(pool.softQuota) {
			return true
		}
	}
	for _, ck := range compiled.byDigest {
		if ck.softQuota != nil && hasElapsed(ck.softQuota.holds) {
			return true
		}
	}
	return false
}

func hasActiveSoftHoldAt(ck *compiledKey, nowMs int64) bool {
	if ck == nil {
		return false
	}
	if ck.softQuota != nil {
		for _, ch := range ck.softQuota.holds {
			if isSoftQuotaHoldBlockingAt(ch.spec, nowMs) {
				return true
			}
		}
	}
	for _, pool := range ck.pools {
		for _, ch := range pool.softQuota {
			if isSoftQuotaHoldBlockingAt(ch.spec, nowMs) {
				return true
			}
		}
	}
	return false
}

func hasActiveModelScopedSoftHoldAt(ck *compiledKey, nowMs int64) bool {
	if ck == nil {
		return false
	}
	if ck.softQuota != nil && ck.softQuota.hasModelScoped {
		for _, ch := range ck.softQuota.holds {
			if ch.spec.ModelSelector != "" && isSoftQuotaHoldBlockingAt(ch.spec, nowMs) {
				return true
			}
		}
	}
	for _, pool := range ck.pools {
		if !pool.hasModelSoftQuota {
			continue
		}
		for _, ch := range pool.softQuota {
			if ch.spec.ModelSelector != "" && isSoftQuotaHoldBlockingAt(ch.spec, nowMs) {
				return true
			}
		}
	}
	return false
}

func (s *PolicyStore) evaluateSoftQuotaHolds(
	ck *compiledKey,
	canonicalModel string,
	isCatalogList bool,
	isWSUpgrade bool,
	nowMs int64,
	snapshotRevision int64,
) *PolicyDecision {
	if ck == nil {
		return nil
	}

	evalList := func(holds []compiledSoftQuotaHold, policyRevision int64, poolID string) *PolicyDecision {
		for _, ch := range holds {
			h := ch.spec
			if !isSoftQuotaHoldBlockingAt(h, nowMs) {
				continue
			}
			limitVal := h.Limit
			usedVal := h.Used
			if h.ModelSelector != "" {
				if isCatalogList || isWSUpgrade {
					continue
				}
				if canonicalModel == "" {
					if h.State == SoftQuotaStateBlocked && h.ResumesAtMs > 0 && nowMs >= h.ResumesAtMs {
						s.triggerAutoRefresh()
					}
					if poolID != "" {
						s.rejectedSoftQuota.Add(1)
						s.rejectedSharedPoolQuota.Add(1)
						return &PolicyDecision{
							Allowed:        false,
							StatusCode:     http.StatusTooManyRequests,
							ErrorCode:      "shared_pool_quota_exceeded",
							Message:        "request model is required to evaluate model-scoped shared pool soft quota hold",
							PoolID:         poolID,
							RuleID:         h.RuleID,
							PolicyRevision: policyRevision,
							Durability:     "none",
							QuotaLimit:     &limitVal,
							QuotaUsed:      &usedVal,
							WindowStartMs:  h.WindowStartMs,
							WindowEndMs:    h.WindowEndMs,
							RequestedModel: h.ModelSelector,
							KeyID:          ck.entry.KeyID,
							KeyDigest:      ck.entry.KeyDigest,
							Revision:       snapshotRevision,
						}
					}
					s.rejectedSoftQuota.Add(1)
					return &PolicyDecision{
						Allowed:        false,
						StatusCode:     http.StatusTooManyRequests,
						ErrorCode:      "soft_quota_exceeded",
						Message:        "request model is required to evaluate model-scoped soft quota hold",
						RuleID:         h.RuleID,
						PolicyRevision: policyRevision,
						Durability:     "none",
						QuotaLimit:     &limitVal,
						QuotaUsed:      &usedVal,
						WindowStartMs:  h.WindowStartMs,
						WindowEndMs:    h.WindowEndMs,
						RequestedModel: h.ModelSelector,
						KeyID:          ck.entry.KeyID,
						KeyDigest:      ck.entry.KeyDigest,
						Revision:       snapshotRevision,
					}
				}
				if canonicalModel != h.ModelSelector {
					continue
				}
			}

			switch h.State {
			case SoftQuotaStateCoverageBlocked:
				s.rejectedSoftCoverage.Add(1)
				msg := "usage coverage is incomplete; fail-closed hold active"
				if h.Reason != "" {
					msg = fmt.Sprintf("usage coverage unavailable (%s)", h.Reason)
				}
				return &PolicyDecision{
					Allowed:        false,
					StatusCode:     http.StatusServiceUnavailable,
					ErrorCode:      "quota_coverage_unavailable",
					Message:        msg,
					PoolID:         poolID,
					RuleID:         h.RuleID,
					PolicyRevision: policyRevision,
					Durability:     "none",
					QuotaLimit:     &limitVal,
					QuotaUsed:      &usedVal,
					WindowStartMs:  h.WindowStartMs,
					WindowEndMs:    h.WindowEndMs,
					RequestedModel: h.ModelSelector,
					KeyID:          ck.entry.KeyID,
					KeyDigest:      ck.entry.KeyDigest,
					Revision:       snapshotRevision,
				}
			case SoftQuotaStateBlocked:
				retryAfter := 0
				if h.ResumesAtMs > nowMs {
					remMs := h.ResumesAtMs - nowMs
					retryAfter = int((remMs + 999) / 1000)
					if retryAfter < 1 {
						retryAfter = 1
					}
				} else if h.ResumesAtMs > 0 {
					retryAfter = 1
					s.triggerAutoRefresh()
				}
				s.rejectedSoftQuota.Add(1)
				if poolID != "" {
					s.rejectedSharedPoolQuota.Add(1)
					msg := "shared pool quota exceeded"
					if h.Reason != "" {
						msg = fmt.Sprintf("shared pool quota hold active (%s)", h.Reason)
					}
					return &PolicyDecision{
						Allowed:           false,
						StatusCode:        http.StatusTooManyRequests,
						ErrorCode:         "shared_pool_quota_exceeded",
						Message:           msg,
						PoolID:            poolID,
						RuleID:            h.RuleID,
						PolicyRevision:    policyRevision,
						Durability:        "none",
						QuotaLimit:        &limitVal,
						QuotaUsed:         &usedVal,
						WindowStartMs:     h.WindowStartMs,
						WindowEndMs:       h.WindowEndMs,
						RetryAfterSeconds: retryAfter,
						RequestedModel:    h.ModelSelector,
						KeyID:             ck.entry.KeyID,
						KeyDigest:         ck.entry.KeyDigest,
						Revision:          snapshotRevision,
					}
				}
				msg := "soft quota exceeded"
				if h.Reason != "" {
					msg = fmt.Sprintf("soft quota hold active (%s)", h.Reason)
				}
				return &PolicyDecision{
					Allowed:           false,
					StatusCode:        http.StatusTooManyRequests,
					ErrorCode:         "soft_quota_exceeded",
					Message:           msg,
					RuleID:            h.RuleID,
					PolicyRevision:    policyRevision,
					Durability:        "none",
					QuotaLimit:        &limitVal,
					QuotaUsed:         &usedVal,
					WindowStartMs:     h.WindowStartMs,
					WindowEndMs:       h.WindowEndMs,
					RetryAfterSeconds: retryAfter,
					RequestedModel:    h.ModelSelector,
					KeyID:             ck.entry.KeyID,
					KeyDigest:         ck.entry.KeyDigest,
					Revision:          snapshotRevision,
				}
			}
		}
		return nil
	}

	if ck.softQuota != nil {
		if d := evalList(ck.softQuota.holds, ck.softQuota.policyRevision, ""); d != nil {
			return d
		}
	}
	for _, pool := range ck.pools {
		if d := evalList(pool.softQuota, pool.poolRevision, pool.poolID); d != nil {
			return d
		}
	}
	return nil
}

// evaluateNonModelSoftQuotaHolds checks only key-wide and shared-pool-wide
// soft quota holds (ModelSelector == ""). Used before Step 4 body pre-read
// when no ModelAccess ACL is active so already-blocked keys fail closed
// without buffering large request payloads in memory.
func (s *PolicyStore) evaluateNonModelSoftQuotaHolds(
	ck *compiledKey,
	nowMs int64,
	snapshotRevision int64,
) *PolicyDecision {
	if ck == nil {
		return nil
	}
	evalList := func(holds []compiledSoftQuotaHold, policyRevision int64, poolID string) *PolicyDecision {
		for _, ch := range holds {
			h := ch.spec
			if h.ModelSelector != "" || !isSoftQuotaHoldBlockingAt(h, nowMs) {
				continue
			}
			limitVal := h.Limit
			usedVal := h.Used
			switch h.State {
			case SoftQuotaStateCoverageBlocked:
				s.rejectedSoftCoverage.Add(1)
				msg := "usage coverage is incomplete; fail-closed hold active"
				if h.Reason != "" {
					msg = fmt.Sprintf("usage coverage unavailable (%s)", h.Reason)
				}
				return &PolicyDecision{
					Allowed:        false,
					StatusCode:     http.StatusServiceUnavailable,
					ErrorCode:      "quota_coverage_unavailable",
					Message:        msg,
					PoolID:         poolID,
					RuleID:         h.RuleID,
					PolicyRevision: policyRevision,
					Durability:     "none",
					QuotaLimit:     &limitVal,
					QuotaUsed:      &usedVal,
					WindowStartMs:  h.WindowStartMs,
					WindowEndMs:    h.WindowEndMs,
					KeyID:          ck.entry.KeyID,
					KeyDigest:      ck.entry.KeyDigest,
					Revision:       snapshotRevision,
				}
			case SoftQuotaStateBlocked:
				retryAfter := 0
				if h.ResumesAtMs > nowMs {
					delta := h.ResumesAtMs - nowMs
					retryAfter = int((delta + 999) / 1000)
					if retryAfter < 1 {
						retryAfter = 1
					}
				} else if h.ResumesAtMs > 0 {
					retryAfter = 1
					s.triggerAutoRefresh()
				}
				s.rejectedSoftQuota.Add(1)
				if poolID != "" {
					s.rejectedSharedPoolQuota.Add(1)
					msg := "shared pool quota exceeded"
					if h.Reason != "" {
						msg = fmt.Sprintf("shared pool quota hold active (%s)", h.Reason)
					}
					return &PolicyDecision{
						Allowed:           false,
						StatusCode:        http.StatusTooManyRequests,
						ErrorCode:         "shared_pool_quota_exceeded",
						Message:           msg,
						PoolID:            poolID,
						RuleID:            h.RuleID,
						PolicyRevision:    policyRevision,
						Durability:        "none",
						QuotaLimit:        &limitVal,
						QuotaUsed:         &usedVal,
						WindowStartMs:     h.WindowStartMs,
						WindowEndMs:       h.WindowEndMs,
						RetryAfterSeconds: retryAfter,
						KeyID:             ck.entry.KeyID,
						KeyDigest:         ck.entry.KeyDigest,
						Revision:          snapshotRevision,
					}
				}
				msg := "soft quota exceeded"
				if h.Reason != "" {
					msg = fmt.Sprintf("soft quota hold active (%s)", h.Reason)
				}
				return &PolicyDecision{
					Allowed:           false,
					StatusCode:        http.StatusTooManyRequests,
					ErrorCode:         "soft_quota_exceeded",
					Message:           msg,
					RuleID:            h.RuleID,
					PolicyRevision:    policyRevision,
					Durability:        "none",
					QuotaLimit:        &limitVal,
					QuotaUsed:         &usedVal,
					WindowStartMs:     h.WindowStartMs,
					WindowEndMs:       h.WindowEndMs,
					RetryAfterSeconds: retryAfter,
					KeyID:             ck.entry.KeyID,
					KeyDigest:         ck.entry.KeyDigest,
					Revision:          snapshotRevision,
				}
			}
		}
		return nil
	}
	if ck.softQuota != nil {
		if d := evalList(ck.softQuota.holds, ck.softQuota.policyRevision, ""); d != nil {
			return d
		}
	}
	for _, pool := range ck.pools {
		if d := evalList(pool.softQuota, pool.poolRevision, pool.poolID); d != nil {
			return d
		}
	}
	return nil
}
