package resourcepolicy

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"
	_ "time/tzdata"
	"unicode/utf8"
)

type ScheduleAccessMode string

const (
	MaxQueueDepth       int = 1024
	MaxGlobalQueueDepth int = 4096
	MaxQueueTimeoutMS   int = 60_000

	ScheduleAccessModeAllowlist ScheduleAccessMode = "allowlist"
	ScheduleAccessModeDenylist  ScheduleAccessMode = "denylist"
	MaxScheduleAccessWindows    int                = 16
	MinutesPerDay               int                = 1440

	MaxAnomalyFailureThreshold   int = 10_000
	MaxAnomalyWindowSeconds      int = 86_400
	MaxAnomalyBanDurationSeconds int = 86_400
	MinAnomalyMaxTrackedIPs      int = 64
	DefaultAnomalyMaxTrackedIPs  int = 4096
	MaxAnomalyMaxTrackedIPs      int = 4096
	MaxAnomalyExemptCIDRs        int = MaxIPAccessEntries
)

// ParseIPAccessCIDRs trims, parses, masks, unmaps IPv4-in-IPv6, and deduplicates
// IP/CIDR entries, enforcing the shared MaxIPAccessEntries bound.
func ParseIPAccessCIDRs(rawCIDRs []string) ([]string, error) {
	if len(rawCIDRs) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(rawCIDRs))
	seen := make(map[netip.Prefix]struct{}, len(rawCIDRs))
	for _, raw := range rawCIDRs {
		canon, pfx, err := parseIPAccessEntry(strings.TrimSpace(raw))
		if err != nil {
			return nil, err
		}
		if _, dup := seen[pfx]; dup {
			continue
		}
		seen[pfx] = struct{}{}
		out = append(out, canon)
	}
	if len(out) > MaxIPAccessEntries {
		return nil, fmt.Errorf("%w: CIDR list supports at most %d entries", ErrInvalidPolicy, MaxIPAccessEntries)
	}
	return out, nil
}

// ScheduleWindowSpec describes one active-hours weekday window in wall-clock minutes.
// StartMinute is in [0, 1439], EndMinute is in [1, 1440], and StartMinute != EndMinute.
// When StartMinute < EndMinute (including EndMinute == 1440), the window matches
// [StartMinute, EndMinute) on each weekday in Days. When StartMinute > EndMinute,
// the window spans midnight: [StartMinute, 1440) on d and [0, EndMinute) on (d+1)%7.
type ScheduleWindowSpec struct {
	Days        []int `json:"days"`
	StartMinute int   `json:"startMinute"`
	EndMinute   int   `json:"endMinute"`
}

func (w ScheduleWindowSpec) Validate() error {
	if len(w.Days) == 0 || len(w.Days) > 7 {
		return fmt.Errorf("%w: scheduleAccess window days must contain 1 to 7 weekdays", ErrInvalidPolicy)
	}
	prev := -1
	for _, day := range w.Days {
		if day < 0 || day > 6 {
			return fmt.Errorf("%w: scheduleAccess window day %d out of range [0, 6]", ErrInvalidPolicy, day)
		}
		if day <= prev {
			return fmt.Errorf("%w: scheduleAccess window days must be sorted and unique", ErrInvalidPolicy)
		}
		prev = day
	}
	if w.StartMinute < 0 || w.StartMinute >= MinutesPerDay {
		return fmt.Errorf("%w: scheduleAccess window startMinute %d out of range [0, %d]", ErrInvalidPolicy, w.StartMinute, MinutesPerDay-1)
	}
	if w.EndMinute < 1 || w.EndMinute > MinutesPerDay {
		return fmt.Errorf("%w: scheduleAccess window endMinute %d out of range [1, %d]", ErrInvalidPolicy, w.EndMinute, MinutesPerDay)
	}
	if w.StartMinute == w.EndMinute {
		return fmt.Errorf("%w: scheduleAccess window startMinute and endMinute must differ", ErrInvalidPolicy)
	}
	return nil
}

// ScheduleAccessSpec carries schedule (active hours) allowlist or denylist access rules.
type ScheduleAccessSpec struct {
	RuleID   RuleID               `json:"ruleId"`
	Mode     ScheduleAccessMode   `json:"mode"`
	Timezone string               `json:"timezone"`
	Windows  []ScheduleWindowSpec `json:"windows"`
}

func validateScheduleTimezone(tz string) error {
	if !utf8.ValidString(tz) || hasControlRune(tz) {
		return fmt.Errorf("%w: scheduleAccess timezone contains invalid UTF-8 or control characters", ErrInvalidPolicy)
	}
	if tz == "" || strings.TrimSpace(tz) != tz {
		return fmt.Errorf("%w: scheduleAccess timezone must be a non-empty IANA timezone without whitespace padding", ErrInvalidPolicy)
	}
	if tz == "Local" || strings.EqualFold(tz, "local") {
		return fmt.Errorf("%w: scheduleAccess timezone must not be %q", ErrInvalidPolicy, tz)
	}
	if _, err := time.LoadLocation(tz); err != nil {
		return fmt.Errorf("%w: invalid scheduleAccess timezone %q", ErrInvalidPolicy, tz)
	}
	return nil
}

func (s ScheduleAccessSpec) Validate() error {
	if err := s.RuleID.Validate(); err != nil {
		return fmt.Errorf("%w: invalid scheduleAccess ruleId: %v", ErrInvalidPolicy, err)
	}
	switch s.Mode {
	case ScheduleAccessModeAllowlist, ScheduleAccessModeDenylist:
	default:
		return fmt.Errorf("%w: unsupported scheduleAccess mode %q", ErrInvalidPolicy, s.Mode)
	}
	if err := validateScheduleTimezone(s.Timezone); err != nil {
		return err
	}
	if len(s.Windows) < 1 || len(s.Windows) > MaxScheduleAccessWindows {
		return fmt.Errorf("%w: scheduleAccess requires 1 to %d windows", ErrInvalidPolicy, MaxScheduleAccessWindows)
	}
	for _, w := range s.Windows {
		if err := w.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// NormalizeScheduleAccessSpec trims mode and timezone, sorts and deduplicates
// window weekdays, and validates the resulting ScheduleAccessSpec.
func NormalizeScheduleAccessSpec(spec ScheduleAccessSpec) (ScheduleAccessSpec, error) {
	out := ScheduleAccessSpec{
		RuleID:   spec.RuleID,
		Mode:     ScheduleAccessMode(strings.ToLower(strings.TrimSpace(string(spec.Mode)))),
		Timezone: strings.TrimSpace(spec.Timezone),
		Windows:  make([]ScheduleWindowSpec, len(spec.Windows)),
	}
	for i, w := range spec.Windows {
		if len(w.Days) == 0 {
			return ScheduleAccessSpec{}, fmt.Errorf("%w: scheduleAccess window days must contain 1 to 7 weekdays", ErrInvalidPolicy)
		}
		days := make([]int, len(w.Days))
		for j, d := range w.Days {
			if d < 0 || d > 6 {
				return ScheduleAccessSpec{}, fmt.Errorf("%w: scheduleAccess window day %d out of range [0, 6]", ErrInvalidPolicy, d)
			}
			days[j] = d
		}
		slices.Sort(days)
		days = slices.Compact(days)
		out.Windows[i] = ScheduleWindowSpec{
			Days:        days,
			StartMinute: w.StartMinute,
			EndMinute:   w.EndMinute,
		}
	}
	if err := out.Validate(); err != nil {
		return ScheduleAccessSpec{}, err
	}
	return out, nil
}

// AnomalyIPBanSpec carries global anomaly-rate temporary IP ban configuration (SE-04).
type AnomalyIPBanSpec struct {
	RuleID             RuleID   `json:"ruleId"`
	Enabled            bool     `json:"enabled"`
	FailureThreshold   int      `json:"failureThreshold"`
	WindowSeconds      int      `json:"windowSeconds"`
	BanDurationSeconds int      `json:"banDurationSeconds"`
	MaxTrackedIPs      int      `json:"maxTrackedIps,omitempty"`
	ExemptCIDRs        []string `json:"exemptCidrs,omitempty"`
}

func (a AnomalyIPBanSpec) Validate() error {
	if err := a.RuleID.Validate(); err != nil {
		return fmt.Errorf("%w: invalid anomalyIpBan ruleId: %v", ErrInvalidPolicy, err)
	}
	if a.FailureThreshold < 1 || a.FailureThreshold > MaxAnomalyFailureThreshold {
		return fmt.Errorf("%w: anomalyIpBan failureThreshold %d out of range [1, %d]", ErrInvalidPolicy, a.FailureThreshold, MaxAnomalyFailureThreshold)
	}
	if a.WindowSeconds < 1 || a.WindowSeconds > MaxAnomalyWindowSeconds {
		return fmt.Errorf("%w: anomalyIpBan windowSeconds %d out of range [1, %d]", ErrInvalidPolicy, a.WindowSeconds, MaxAnomalyWindowSeconds)
	}
	if a.BanDurationSeconds < 1 || a.BanDurationSeconds > MaxAnomalyBanDurationSeconds {
		return fmt.Errorf("%w: anomalyIpBan banDurationSeconds %d out of range [1, %d]", ErrInvalidPolicy, a.BanDurationSeconds, MaxAnomalyBanDurationSeconds)
	}
	if a.MaxTrackedIPs != 0 && (a.MaxTrackedIPs < MinAnomalyMaxTrackedIPs || a.MaxTrackedIPs > MaxAnomalyMaxTrackedIPs) {
		return fmt.Errorf("%w: anomalyIpBan maxTrackedIps %d must be 0 or in [%d, %d]", ErrInvalidPolicy, a.MaxTrackedIPs, MinAnomalyMaxTrackedIPs, MaxAnomalyMaxTrackedIPs)
	}
	if len(a.ExemptCIDRs) > MaxAnomalyExemptCIDRs {
		return fmt.Errorf("%w: anomalyIpBan exemptCidrs supports at most %d entries", ErrInvalidPolicy, MaxAnomalyExemptCIDRs)
	}
	seen := make(map[netip.Prefix]struct{}, len(a.ExemptCIDRs))
	for _, raw := range a.ExemptCIDRs {
		_, pfx, err := parseIPAccessEntry(raw)
		if err != nil {
			return fmt.Errorf("%w: invalid anomalyIpBan exemptCidr %q: %v", ErrInvalidPolicy, raw, err)
		}
		if _, dup := seen[pfx]; dup {
			return fmt.Errorf("%w: duplicate anomalyIpBan exemptCidr %q", ErrInvalidPolicy, raw)
		}
		seen[pfx] = struct{}{}
	}
	return nil
}

// NormalizeAnomalyIPBanSpec normalizes exemptCidrs via ParseIPAccessCIDRs and
// validates the resulting AnomalyIPBanSpec.
func NormalizeAnomalyIPBanSpec(spec AnomalyIPBanSpec) (AnomalyIPBanSpec, error) {
	exempt, err := ParseIPAccessCIDRs(spec.ExemptCIDRs)
	if err != nil {
		return AnomalyIPBanSpec{}, err
	}
	out := AnomalyIPBanSpec{
		RuleID:             spec.RuleID,
		Enabled:            spec.Enabled,
		FailureThreshold:   spec.FailureThreshold,
		WindowSeconds:      spec.WindowSeconds,
		BanDurationSeconds: spec.BanDurationSeconds,
		MaxTrackedIPs:      spec.MaxTrackedIPs,
		ExemptCIDRs:        exempt,
	}
	if err := out.Validate(); err != nil {
		return AnomalyIPBanSpec{}, err
	}
	return out, nil
}
