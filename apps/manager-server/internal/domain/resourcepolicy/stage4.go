package resourcepolicy

import (
	"fmt"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
)

// NormalizeModelTrafficSpec canonicalizes Model and validates the ModelTrafficSpec.
func NormalizeModelTrafficSpec(spec ModelTrafficSpec) (ModelTrafficSpec, error) {
	canonical, err := CanonicalizeRequestedModel(spec.Model)
	if err != nil {
		return ModelTrafficSpec{}, err
	}
	spec.Model = canonical
	if err := spec.Validate(); err != nil {
		return ModelTrafficSpec{}, err
	}
	return spec, nil
}

// GlobalTrafficSpec carries installation-wide ingress traffic governance limits.
type GlobalTrafficSpec struct {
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

func (g *GlobalTrafficSpec) IsZero() bool {
	return g == nil || (g.MaxConcurrentRequests == 0 &&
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
		g.QueueTimeoutMs == 0)
}

func (g GlobalTrafficSpec) Validate() error {
	if g.MaxConcurrentRequests < 0 || g.MaxRequestBodyBytes < 0 ||
		g.InvalidKeyRPM < 0 || g.InvalidKeyBurst < 0 ||
		g.GlobalRPM < 0 || g.GlobalBurst < 0 ||
		g.GlobalRPS < 0 || g.GlobalRPSBurst < 0 ||
		g.MaxWSConnections < 0 ||
		g.IPRPM < 0 || g.IPBurst < 0 ||
		g.IPRPS < 0 || g.IPRPSBurst < 0 ||
		g.IPMaxConcurrent < 0 ||
		g.QueueMaxDepth < 0 || g.QueueTimeoutMs < 0 {
		return fmt.Errorf("%w: globalTraffic limits must be non-negative", ErrInvalidPolicy)
	}
	if g.MaxRequestBodyBytes > MaxTrafficRequestBodyBytes {
		return fmt.Errorf("%w: globalTraffic.maxRequestBodyBytes exceeds %d bytes", ErrInvalidPolicy, MaxTrafficRequestBodyBytes)
	}
	if g.InvalidKeyBurst > 0 && g.InvalidKeyRPM <= 0 {
		return fmt.Errorf("%w: globalTraffic.invalidKeyBurst requires positive invalidKeyRpm", ErrInvalidPolicy)
	}
	if g.GlobalBurst > 0 && g.GlobalRPM <= 0 {
		return fmt.Errorf("%w: globalTraffic.globalBurst requires positive globalRpm", ErrInvalidPolicy)
	}
	if g.GlobalRPSBurst > 0 && g.GlobalRPS <= 0 {
		return fmt.Errorf("%w: globalTraffic.globalRpsBurst requires positive globalRps", ErrInvalidPolicy)
	}
	if g.IPBurst > 0 && g.IPRPM <= 0 {
		return fmt.Errorf("%w: globalTraffic.ipBurst requires positive ipRpm", ErrInvalidPolicy)
	}
	if g.IPRPSBurst > 0 && g.IPRPS <= 0 {
		return fmt.Errorf("%w: globalTraffic.ipRpsBurst requires positive ipRps", ErrInvalidPolicy)
	}
	if g.QueueMaxDepth > MaxGlobalQueueDepth {
		return fmt.Errorf("%w: globalTraffic.queueMaxDepth exceeds %d", ErrInvalidPolicy, MaxGlobalQueueDepth)
	}
	if g.QueueTimeoutMs > MaxQueueTimeoutMS {
		return fmt.Errorf("%w: globalTraffic.queueTimeoutMs exceeds %d ms", ErrInvalidPolicy, MaxQueueTimeoutMS)
	}
	if (g.QueueMaxDepth > 0) != (g.QueueTimeoutMs > 0) {
		return fmt.Errorf("%w: globalTraffic.queueMaxDepth and globalTraffic.queueTimeoutMs must both be positive when queueing is enabled", ErrInvalidPolicy)
	}
	if g.QueueMaxDepth > 0 && g.MaxConcurrentRequests <= 0 && g.IPMaxConcurrent <= 0 {
		return fmt.Errorf("%w: globalTraffic.queueMaxDepth requires positive maxConcurrentRequests or ipMaxConcurrent", ErrInvalidPolicy)
	}
	return nil
}

// GlobalAccessSpec carries installation-wide IP, endpoint, schedule ACL, and anomaly IP ban rules.
type GlobalAccessSpec struct {
	IPAccess       *IPAccessSpec       `json:"ipAccess,omitempty"`
	EndpointAccess *EndpointAccessSpec `json:"endpointAccess,omitempty"`
	ScheduleAccess *ScheduleAccessSpec `json:"scheduleAccess,omitempty"`
	AnomalyIPBan   *AnomalyIPBanSpec   `json:"anomalyIpBan,omitempty"`
}

func (g *GlobalAccessSpec) IsZero() bool {
	return g == nil || (g.IPAccess == nil && g.EndpointAccess == nil && g.ScheduleAccess == nil && g.AnomalyIPBan == nil)
}

// AllRuleIDs returns all non-empty RuleIDs referenced by this GlobalAccessSpec.
func (g *GlobalAccessSpec) AllRuleIDs() []RuleID {
	if g == nil {
		return nil
	}
	ids := make([]RuleID, 0, 4)
	if g.IPAccess != nil && g.IPAccess.RuleID != "" {
		ids = append(ids, g.IPAccess.RuleID)
	}
	if g.EndpointAccess != nil && g.EndpointAccess.RuleID != "" {
		ids = append(ids, g.EndpointAccess.RuleID)
	}
	if g.ScheduleAccess != nil && g.ScheduleAccess.RuleID != "" {
		ids = append(ids, g.ScheduleAccess.RuleID)
	}
	if g.AnomalyIPBan != nil && g.AnomalyIPBan.RuleID != "" {
		ids = append(ids, g.AnomalyIPBan.RuleID)
	}
	return ids
}

func (g GlobalAccessSpec) Validate() error {
	seen := make(map[RuleID]string, 4)
	addUnique := func(name string, id RuleID) error {
		if prev, dup := seen[id]; dup {
			return fmt.Errorf("%w: globalAccess %s and %s must use distinct ruleIds", ErrInvalidPolicy, prev, name)
		}
		seen[id] = name
		return nil
	}
	if g.IPAccess != nil {
		if err := g.IPAccess.Validate(); err != nil {
			return err
		}
		if err := addUnique("ipAccess", g.IPAccess.RuleID); err != nil {
			return err
		}
	}
	if g.EndpointAccess != nil {
		if err := g.EndpointAccess.Validate(); err != nil {
			return err
		}
		if err := addUnique("endpointAccess", g.EndpointAccess.RuleID); err != nil {
			return err
		}
	}
	if g.ScheduleAccess != nil {
		if err := g.ScheduleAccess.Validate(); err != nil {
			return err
		}
		if err := addUnique("scheduleAccess", g.ScheduleAccess.RuleID); err != nil {
			return err
		}
	}
	if g.AnomalyIPBan != nil {
		if err := g.AnomalyIPBan.Validate(); err != nil {
			return err
		}
		if err := addUnique("anomalyIpBan", g.AnomalyIPBan.RuleID); err != nil {
			return err
		}
	}
	return nil
}

// GlobalGovernanceConfig is the persisted installation-wide access & traffic singleton.
type GlobalGovernanceConfig struct {
	Revision      Revision           `json:"revision"`
	GlobalAccess  *GlobalAccessSpec  `json:"globalAccess,omitempty"`
	GlobalTraffic *GlobalTrafficSpec `json:"globalTraffic,omitempty"`
	UpdatedAtMS   int64              `json:"updatedAtMs"`
}

func (c GlobalGovernanceConfig) Validate() error {
	if c.Revision < InitialRevision || c.Revision > math.MaxInt64 {
		return fmt.Errorf("%w: global governance revision out of range", ErrInvalidPolicy)
	}
	if c.UpdatedAtMS < 0 {
		return fmt.Errorf("%w: global governance updatedAtMs must not be negative", ErrInvalidPolicy)
	}
	if c.GlobalAccess != nil {
		if err := c.GlobalAccess.Validate(); err != nil {
			return err
		}
	}
	if c.GlobalTraffic != nil {
		if err := c.GlobalTraffic.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// SharedQuotaPool represents a multi-key shared quota pool evaluated collectively
// across all member API keys (RG-02).
type SharedQuotaPool struct {
	ID          PoolID      `json:"id"`
	Name        string      `json:"name"`
	Revision    Revision    `json:"revision"`
	State       State       `json:"state"`
	Rules       []QuotaRule `json:"rules"`
	CreatedAtMS int64       `json:"createdAtMs"`
	UpdatedAtMS int64       `json:"updatedAtMs"`
}

func ValidatePoolName(name string) error {
	if !utf8.ValidString(name) {
		return fmt.Errorf("%w: pool name must be valid UTF-8", ErrInvalidPolicy)
	}
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || trimmed != name {
		return fmt.Errorf("%w: pool name must be non-empty without leading or trailing whitespace", ErrInvalidPolicy)
	}
	if utf8.RuneCountInString(trimmed) > MaxPoolNameLength {
		return fmt.Errorf("%w: pool name exceeds %d characters", ErrInvalidPolicy, MaxPoolNameLength)
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return fmt.Errorf("%w: pool name must not contain control characters", ErrInvalidPolicy)
		}
	}
	return nil
}

func (p SharedQuotaPool) Validate() error {
	if err := p.ID.Validate(); err != nil {
		return err
	}
	if err := ValidatePoolName(p.Name); err != nil {
		return err
	}
	if p.Revision < InitialRevision || p.Revision > math.MaxInt64 {
		return fmt.Errorf("%w: pool revision out of range", ErrInvalidPolicy)
	}
	if p.State != StateActive && p.State != StateDisabled {
		return fmt.Errorf("%w: unsupported pool state %q", ErrInvalidPolicy, p.State)
	}
	if len(p.Rules) < 1 || len(p.Rules) > MaxPoolRules {
		return fmt.Errorf("%w: shared pool requires 1 to %d rules", ErrInvalidPolicy, MaxPoolRules)
	}
	seenRuleIDs := make(map[RuleID]bool, len(p.Rules))
	for _, rule := range p.Rules {
		if rule.ID == "" {
			return fmt.Errorf("%w: shared pool rule requires a valid RuleID", ErrInvalidPolicy)
		}
		if rule.Enforcement != EnforcementSoft && rule.Enforcement != EnforcementHard {
			return fmt.Errorf("%w: shared pool rule requires enforceable mode %q or %q, got %q", ErrInvalidPolicy, EnforcementSoft, EnforcementHard, rule.Enforcement)
		}
		if err := rule.ValidateWithDefaults(rule.Enforcement, ActionReject); err != nil {
			return err
		}
		if seenRuleIDs[rule.ID] {
			return fmt.Errorf("%w: duplicate pool rule_id %q", ErrInvalidPolicy, rule.ID)
		}
		seenRuleIDs[rule.ID] = true
	}
	if p.CreatedAtMS <= 0 || p.UpdatedAtMS < p.CreatedAtMS {
		return fmt.Errorf("%w: invalid pool timestamps", ErrInvalidPolicy)
	}
	return nil
}

// PoolMembership links one canonical APIKeyID to one SharedQuotaPool.
type PoolMembership struct {
	PoolID      PoolID            `json:"poolId"`
	APIKeyID    identity.APIKeyID `json:"apiKeyId"`
	CreatedAtMS int64             `json:"createdAtMs"`
}

func (m PoolMembership) Validate() error {
	if err := m.PoolID.Validate(); err != nil {
		return err
	}
	if err := m.APIKeyID.Validate(); err != nil {
		return err
	}
	if m.CreatedAtMS <= 0 {
		return fmt.Errorf("%w: pool membership createdAtMs must be positive", ErrInvalidPolicy)
	}
	return nil
}
