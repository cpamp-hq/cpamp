package ingress

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	ScheduleAccessModeAllowlist = "allowlist"
	ScheduleAccessModeDenylist  = "denylist"
	MaxScheduleAccessWindows    = 16
	MinutesPerDay               = 1440
)

// ScheduleWindowSpec defines a single weekly active-hours time window.
// Days contains sorted unique weekdays 0..6 (0=Sunday .. 6=Saturday).
// StartMinute is in [0, 1439], EndMinute is in [1, 1440], and StartMinute != EndMinute.
// When StartMinute > EndMinute, the window spans midnight from day d [StartMinute, 1440)
// into day (d+1)%7 [0, EndMinute).
type ScheduleWindowSpec struct {
	Days        []int `json:"days"`
	StartMinute int   `json:"startMinute"`
	EndMinute   int   `json:"endMinute"`
}

// ScheduleAccessSpec defines global schedule (active hours) access rules.
type ScheduleAccessSpec struct {
	RuleID   string               `json:"ruleId"`
	Mode     string               `json:"mode"`
	Timezone string               `json:"timezone"`
	Windows  []ScheduleWindowSpec `json:"windows"`
}

// KeyScheduleAccessSpec defines per-key schedule (active hours) access rules.
type KeyScheduleAccessSpec struct {
	PolicyID       string               `json:"policyId"`
	PolicyRevision int64                `json:"policyRevision"`
	RuleID         string               `json:"ruleId"`
	Mode           string               `json:"mode"`
	Timezone       string               `json:"timezone"`
	Windows        []ScheduleWindowSpec `json:"windows"`
}

type compiledScheduleWindow struct {
	dayMask     uint8
	startMinute int
	endMinute   int
}

type compiledScheduleAccess struct {
	policyID       string
	policyRevision int64
	ruleID         string
	mode           string
	timezone       string
	location       *time.Location
	windows        []compiledScheduleWindow
}

func validateAndCompileScheduleAccess(
	scopeDesc string,
	policyID string,
	policyRevision int64,
	hasPolicyMeta bool,
	ruleID string,
	mode string,
	timezone string,
	windows []ScheduleWindowSpec,
) ([]ScheduleWindowSpec, *compiledScheduleAccess, error) {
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
	if mode != ScheduleAccessModeAllowlist && mode != ScheduleAccessModeDenylist {
		return nil, nil, fmt.Errorf("%s has invalid mode %q", scopeDesc, mode)
	}
	if timezone == "" || strings.TrimSpace(timezone) != timezone || strings.EqualFold(timezone, "local") {
		return nil, nil, fmt.Errorf("%s requires a valid IANA timezone, got %q", scopeDesc, timezone)
	}
	loc, err := time.LoadLocation(timezone)
	if err != nil {
		return nil, nil, fmt.Errorf("%s invalid IANA timezone %q: %w", scopeDesc, timezone, err)
	}
	if len(windows) < 1 || len(windows) > MaxScheduleAccessWindows {
		return nil, nil, fmt.Errorf("%s windows count %d must be in [1, %d]", scopeDesc, len(windows), MaxScheduleAccessWindows)
	}

	normWindows := make([]ScheduleWindowSpec, len(windows))
	compiledWindows := make([]compiledScheduleWindow, len(windows))
	for i, w := range windows {
		if len(w.Days) == 0 || len(w.Days) > 7 {
			return nil, nil, fmt.Errorf("%s windows[%d].days count %d must be in [1, 7]", scopeDesc, i, len(w.Days))
		}
		var mask uint8
		normDays := make([]int, len(w.Days))
		for j, d := range w.Days {
			if d < 0 || d > 6 {
				return nil, nil, fmt.Errorf("%s windows[%d].days[%d] %d must be in [0, 6]", scopeDesc, i, j, d)
			}
			bit := uint8(1 << uint(d))
			if mask&bit != 0 {
				return nil, nil, fmt.Errorf("%s windows[%d].days contains duplicate weekday %d", scopeDesc, i, d)
			}
			mask |= bit
			normDays[j] = d
		}
		slices.Sort(normDays)

		if w.StartMinute < 0 || w.StartMinute >= MinutesPerDay {
			return nil, nil, fmt.Errorf("%s windows[%d].startMinute %d must be in [0, %d]", scopeDesc, i, w.StartMinute, MinutesPerDay-1)
		}
		if w.EndMinute < 1 || w.EndMinute > MinutesPerDay {
			return nil, nil, fmt.Errorf("%s windows[%d].endMinute %d must be in [1, %d]", scopeDesc, i, w.EndMinute, MinutesPerDay)
		}
		if w.StartMinute == w.EndMinute {
			return nil, nil, fmt.Errorf("%s windows[%d] startMinute (%d) must not equal endMinute", scopeDesc, i, w.StartMinute)
		}

		normWindows[i] = ScheduleWindowSpec{
			Days:        normDays,
			StartMinute: w.StartMinute,
			EndMinute:   w.EndMinute,
		}
		compiledWindows[i] = compiledScheduleWindow{
			dayMask:     mask,
			startMinute: w.StartMinute,
			endMinute:   w.EndMinute,
		}
	}

	return normWindows, &compiledScheduleAccess{
		policyID:       policyID,
		policyRevision: policyRevision,
		ruleID:         ruleID,
		mode:           mode,
		timezone:       timezone,
		location:       loc,
		windows:        compiledWindows,
	}, nil
}

func validateAndCompileGlobalScheduleAccess(raw *ScheduleAccessSpec) (*ScheduleAccessSpec, *compiledScheduleAccess, error) {
	if raw == nil {
		return nil, nil, nil
	}
	normWindows, compiled, err := validateAndCompileScheduleAccess(
		"policy snapshot globalAccess.scheduleAccess",
		"",
		0,
		false,
		raw.RuleID,
		raw.Mode,
		raw.Timezone,
		raw.Windows,
	)
	if err != nil {
		return nil, nil, err
	}
	spec := &ScheduleAccessSpec{
		RuleID:   compiled.ruleID,
		Mode:     compiled.mode,
		Timezone: compiled.timezone,
		Windows:  normWindows,
	}
	return spec, compiled, nil
}

func validateAndCompileKeyScheduleAccess(keyID string, raw *KeyScheduleAccessSpec) (*KeyScheduleAccessSpec, *compiledScheduleAccess, error) {
	if raw == nil {
		return nil, nil, nil
	}
	normWindows, compiled, err := validateAndCompileScheduleAccess(
		fmt.Sprintf("policy snapshot key %q scheduleAccess", keyID),
		raw.PolicyID,
		raw.PolicyRevision,
		true,
		raw.RuleID,
		raw.Mode,
		raw.Timezone,
		raw.Windows,
	)
	if err != nil {
		return nil, nil, err
	}
	spec := &KeyScheduleAccessSpec{
		PolicyID:       compiled.policyID,
		PolicyRevision: compiled.policyRevision,
		RuleID:         compiled.ruleID,
		Mode:           compiled.mode,
		Timezone:       compiled.timezone,
		Windows:        normWindows,
	}
	return spec, compiled, nil
}

// allowsAt evaluates whether now is permitted by the compiled schedule rule using
// pure local wall-clock time in c.location, safely handling cross-midnight spans
// and DST spring-forward / fall-back transitions.
func (c *compiledScheduleAccess) allowsAt(now time.Time) bool {
	if c == nil {
		return true
	}
	local := now.In(c.location)
	day := int(local.Weekday())
	prevDay := (day + 6) % 7
	minute := local.Hour()*60 + local.Minute()
	dayBit := uint8(1 << uint(day))
	prevDayBit := uint8(1 << uint(prevDay))

	matched := false
	for _, w := range c.windows {
		if w.startMinute < w.endMinute {
			if (w.dayMask&dayBit) != 0 && minute >= w.startMinute && minute < w.endMinute {
				matched = true
				break
			}
		} else {
			if ((w.dayMask&dayBit) != 0 && minute >= w.startMinute) ||
				((w.dayMask&prevDayBit) != 0 && minute < w.endMinute) {
				matched = true
				break
			}
		}
	}

	switch c.mode {
	case ScheduleAccessModeAllowlist:
		return matched
	case ScheduleAccessModeDenylist:
		return !matched
	default:
		return false
	}
}

func cloneScheduleWindows(src []ScheduleWindowSpec) []ScheduleWindowSpec {
	if src == nil {
		return nil
	}
	out := make([]ScheduleWindowSpec, len(src))
	for i, w := range src {
		out[i] = ScheduleWindowSpec{
			Days:        slices.Clone(w.Days),
			StartMinute: w.StartMinute,
			EndMinute:   w.EndMinute,
		}
	}
	return out
}

func cloneScheduleAccessSpec(src *ScheduleAccessSpec) *ScheduleAccessSpec {
	if src == nil {
		return nil
	}
	cp := *src
	cp.Windows = cloneScheduleWindows(src.Windows)
	return &cp
}

func cloneKeyScheduleAccessSpec(src *KeyScheduleAccessSpec) *KeyScheduleAccessSpec {
	if src == nil {
		return nil
	}
	cp := *src
	cp.Windows = cloneScheduleWindows(src.Windows)
	return &cp
}

func scheduleWindowsEqual(a, b []ScheduleWindowSpec) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].StartMinute != b[i].StartMinute ||
			a[i].EndMinute != b[i].EndMinute ||
			!slices.Equal(a[i].Days, b[i].Days) {
			return false
		}
	}
	return true
}

func scheduleAccessSpecsEqual(a, b *ScheduleAccessSpec) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.RuleID == b.RuleID &&
		a.Mode == b.Mode &&
		a.Timezone == b.Timezone &&
		scheduleWindowsEqual(a.Windows, b.Windows)
}

func keyScheduleAccessSpecsEqual(a, b *KeyScheduleAccessSpec) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.PolicyID == b.PolicyID &&
		a.PolicyRevision == b.PolicyRevision &&
		a.RuleID == b.RuleID &&
		a.Mode == b.Mode &&
		a.Timezone == b.Timezone &&
		scheduleWindowsEqual(a.Windows, b.Windows)
}
