// SPDX-License-Identifier: GPL-3.0-or-later

package core

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Governor is a cpufreq scaling governor supported by amd-pstate in active mode.
type Governor uint8

const (
	Powersave Governor = iota + 1
	GovernorPerformance
)

var governorNames = [...]string{Powersave: "powersave", GovernorPerformance: "performance"}

func (g Governor) String() string { return enumString(governorNames[:], uint8(g), "Governor") }

// ParseGovernor parses a governor name as sysfs spells it.
func ParseGovernor(s string) (Governor, error) {
	v, err := parseEnum(governorNames[:], s, "governor")
	return Governor(v), err
}

// EPP is an amd-pstate energy_performance_preference. The kernel's "default"
// isn't one: it is stored as a concrete value and never reads back as
// "default", so it could never be seen as applied.
type EPP uint8

const (
	EPPPerformance EPP = iota + 1
	EPPBalancePerformance
	EPPBalancePower
	EPPPower
)

var eppNames = [...]string{
	EPPPerformance:        "performance",
	EPPBalancePerformance: "balance_performance",
	EPPBalancePower:       "balance_power",
	EPPPower:              "power",
}

func (e EPP) String() string { return enumString(eppNames[:], uint8(e), "EPP") }

// ParseEPP parses an EPP name as sysfs spells it.
func ParseEPP(s string) (EPP, error) {
	v, err := parseEnum(eppNames[:], s, "epp")
	return EPP(v), err
}

// MinFreq is a symbolic minimum frequency, resolved against sysfs at apply time.
type MinFreq uint8

const (
	// MinLowest is cpuinfo_min_freq.
	MinLowest MinFreq = iota + 1
	// MinLowestNonlinear is amd_pstate_lowest_nonlinear_freq.
	MinLowestNonlinear
)

var minFreqNames = [...]string{MinLowest: "lowest", MinLowestNonlinear: "lowest_nonlinear"}

func (m MinFreq) String() string { return enumString(minFreqNames[:], uint8(m), "MinFreq") }

// ParseMinFreq parses "lowest" or "lowest_nonlinear".
func ParseMinFreq(s string) (MinFreq, error) {
	v, err := parseEnum(minFreqNames[:], s, "min_freq")
	return MinFreq(v), err
}

// MaxFreq is a maximum frequency: the hardware maximum, or a cap in kHz.
// The zero value is the hardware maximum.
type MaxFreq struct{ khz uint32 }

// MaxHardware is cpuinfo_max_freq, read after boost is written.
var MaxHardware = MaxFreq{}

// MaxKHz returns a cap at khz, which must be positive.
func MaxKHz(khz uint32) (MaxFreq, error) {
	if khz == 0 {
		return MaxFreq{}, errors.New("max_freq must be positive")
	}
	return MaxFreq{khz: khz}, nil
}

// KHz returns the cap, and false for the hardware maximum.
func (m MaxFreq) KHz() (uint32, bool) { return m.khz, m.khz != 0 }

func (m MaxFreq) String() string {
	if m.khz == 0 {
		return "max"
	}
	return strconv.FormatUint(uint64(m.khz), 10)
}

// ParseMaxFreq parses "max" or a decimal kHz value.
func ParseMaxFreq(s string) (MaxFreq, error) {
	if s == "max" {
		return MaxHardware, nil
	}
	n, err := strconv.ParseUint(s, 10, 32)
	if err != nil {
		return MaxFreq{}, fmt.Errorf("max_freq %q: want \"max\" or a frequency in kHz", s)
	}
	return MaxKHz(uint32(n))
}

// CPUSettings is the full set of CPU settings pwrd applies: MaxTemp to the
// whole CPU, the others to every cpufreq policy.
// Config and CPUPatch.Apply yield valid ones; the zero value is invalid.
type CPUSettings struct {
	Governor Governor
	EPP      EPP
	Boost    bool
	MinFreq  MinFreq
	MaxFreq  MaxFreq
	MaxTemp  MaxTemp
}

// ErrGovernorEPP is returned for the performance governor with an EPP other
// than performance, which amd-pstate rejects.
var ErrGovernorEPP = errors.New("the performance governor requires epp \"performance\"")

// Validate checks the cross-field invariants.
func (c CPUSettings) Validate() error {
	if c.Governor == 0 || c.EPP == 0 || c.MinFreq == 0 {
		return errors.New("incomplete CPU settings")
	}
	if c.Governor == GovernorPerformance && c.EPP != EPPPerformance {
		return ErrGovernorEPP
	}
	return nil
}

// Patch returns the patch that sets every setting to c's.
func (c CPUSettings) Patch() CPUPatch {
	return CPUPatch{Governor: &c.Governor, EPP: &c.EPP, Boost: &c.Boost, MinFreq: &c.MinFreq, MaxFreq: &c.MaxFreq, MaxTemp: &c.MaxTemp}
}

func (c CPUSettings) String() string { return c.Patch().String() }

// CPUPatch is a partial CPUSettings: nil fields keep the underlying value.
// It is the shape of overrides and of config tables.
type CPUPatch struct {
	Governor *Governor
	EPP      *EPP
	Boost    *bool
	MinFreq  *MinFreq
	MaxFreq  *MaxFreq
	MaxTemp  *MaxTemp
}

// IsEmpty reports whether the patch changes nothing.
func (p CPUPatch) IsEmpty() bool {
	return p.Governor == nil && p.EPP == nil && p.Boost == nil && p.MinFreq == nil && p.MaxFreq == nil && p.MaxTemp == nil
}

// String lists the settings p sets, as "epp=power boost=false".
func (p CPUPatch) String() string {
	var out []string
	if p.Governor != nil {
		out = append(out, "governor="+p.Governor.String())
	}
	if p.EPP != nil {
		out = append(out, "epp="+p.EPP.String())
	}
	if p.Boost != nil {
		out = append(out, "boost="+strconv.FormatBool(*p.Boost))
	}
	if p.MinFreq != nil {
		out = append(out, "min_freq="+p.MinFreq.String())
	}
	if p.MaxFreq != nil {
		out = append(out, "max_freq="+p.MaxFreq.String())
	}
	if p.MaxTemp != nil {
		out = append(out, "max_temp="+p.MaxTemp.String())
	}
	return strings.Join(out, " ")
}

// missing names the settings p leaves unset.
func (p CPUPatch) missing() []string {
	var out []string
	for _, f := range []struct {
		name  string
		unset bool
	}{
		{"governor", p.Governor == nil}, {"epp", p.EPP == nil}, {"boost", p.Boost == nil},
		{"min_freq", p.MinFreq == nil}, {"max_freq", p.MaxFreq == nil},
		{"max_temp", p.MaxTemp == nil},
	} {
		if f.unset {
			out = append(out, f.name)
		}
	}
	return out
}

// clone returns a copy that shares no memory with p.
func (p CPUPatch) clone() CPUPatch {
	return CPUPatch{Governor: clonePtr(p.Governor), EPP: clonePtr(p.EPP), Boost: clonePtr(p.Boost), MinFreq: clonePtr(p.MinFreq), MaxFreq: clonePtr(p.MaxFreq), MaxTemp: clonePtr(p.MaxTemp)}
}

func clonePtr[T any](v *T) *T {
	if v == nil {
		return nil
	}
	c := *v
	return &c
}

// Apply returns base with the patch's fields replaced, and validates the result.
func (p CPUPatch) Apply(base CPUSettings) (CPUSettings, error) {
	out := base
	if p.Governor != nil {
		out.Governor = *p.Governor
	}
	if p.EPP != nil {
		out.EPP = *p.EPP
	}
	if p.Boost != nil {
		out.Boost = *p.Boost
	}
	if p.MinFreq != nil {
		out.MinFreq = *p.MinFreq
	}
	if p.MaxFreq != nil {
		out.MaxFreq = *p.MaxFreq
	}
	if p.MaxTemp != nil {
		out.MaxTemp = *p.MaxTemp
	}
	return out, out.Validate()
}

func enumString(names []string, v uint8, typ string) string {
	if v != 0 && int(v) < len(names) {
		return names[v]
	}
	return fmt.Sprintf("%s(%d)", typ, v)
}

func parseEnum(names []string, s, what string) (uint8, error) {
	for i, n := range names {
		if i != 0 && n == s {
			return uint8(i), nil
		}
	}
	return 0, fmt.Errorf("unknown %s %q", what, s)
}
