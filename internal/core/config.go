// SPDX-License-Identifier: GPL-3.0-or-later

package core

import (
	"errors"
	"fmt"
	"iter"
	"strings"
)

// Origin is where a resolved setting comes from: a user table, or a built-in one.
type Origin struct {
	Table   TableKey
	BuiltIn bool
}

func (o Origin) String() string {
	if o.BuiltIn {
		return "built-in " + o.Table.String()
	}
	return o.Table.String()
}

// Origins holds the origin of each CPU setting.
type Origins struct {
	Governor, EPP, Boost, MinFreq, MaxFreq Origin
}

// Resolved is a cell's CPU settings, with where each one comes from.
type Resolved struct {
	CPU     CPUSettings
	Origins Origins
}

// Config is the user's validated intent. Build it with NewConfig; the zero
// value is invalid.
type Config struct {
	// BatteryAware: when false, the CPU settings ignore the power source and
	// come from the profile's source-less tables. The firmware's mode
	// restriction still applies.
	BatteryAware bool
	// RememberProfile: on a source change, write the profile last chosen
	// on the new source.
	RememberProfile bool

	// tables holds the user's tables only: the built-ins stay a separate,
	// lower layer, so writing the config out never promotes them.
	tables map[TableKey]CPUPatch
	// cells is indexed by profile, then source. Source 0 is the source-less
	// cell, read when BatteryAware is off. Cells the firmware never runs
	// stay zero.
	cells [len(Profiles) + 1][len(Sources) + 1]Resolved
}

// builtinTables are pwrd's defaults, which match ppd's amd_pstate mapping
// with no frequency cap. They resolve below every user table.
var builtinTables = func() map[TableKey]CPUPatch {
	gov := func(g Governor) *Governor { return &g }
	epp := func(e EPP) *EPP { return &e }
	boolean := func(b bool) *bool { return &b }
	minFreq := func(m MinFreq) *MinFreq { return &m }
	maxFreq := MaxHardware
	return map[TableKey]CPUPatch{
		// The performance settings, so custom and max-power share them.
		{DefaultProfile, DefaultSource}: {
			Governor: gov(GovernorPerformance), EPP: epp(EPPPerformance), Boost: boolean(true),
			MinFreq: minFreq(MinLowestNonlinear), MaxFreq: &maxFreq,
		},
		{ForProfile(LowPower), DefaultSource}: {Governor: gov(Powersave), EPP: epp(EPPPower), Boost: boolean(false), MinFreq: minFreq(MinLowest)},
		{ForProfile(Balanced), DefaultSource}: {Governor: gov(Powersave), EPP: epp(EPPBalancePerformance)},
		// ppd keys balanced's EPP on UPower's OnBattery, which is false on USB-C.
		{ForProfile(Balanced), OnBattery}: {EPP: epp(EPPBalancePower)},
	}
}()

// NewConfig validates the user's tables, all partial, and resolves every
// cell the firmware runs. A profile's table is rejected if no source it
// matches runs that profile, since it could never take effect. Every cell,
// source-less ones included, must resolve to valid settings whatever
// batteryAware is, so toggling it can't produce an invalid config.
func NewConfig(batteryAware, rememberProfile bool, tables map[TableKey]CPUPatch) (Config, error) {
	c := Config{BatteryAware: batteryAware, RememberProfile: rememberProfile, tables: make(map[TableKey]CPUPatch, len(tables))}
	var errs []error
	for k, patch := range tables {
		switch {
		case !k.valid():
			errs = append(errs, fmt.Errorf("invalid table %d.%d", uint8(k.Profile), uint8(k.Source)))
		case !k.reachable():
			errs = append(errs, fmt.Errorf("%s: the firmware never runs %s on %s", k, k.Profile, k.Source))
		default:
			c.tables[k] = patch.clone()
		}
	}
	if len(errs) > 0 {
		return Config{}, errors.Join(errs...)
	}

	// Cells failing for the same reason, from the same origins, are reported
	// together: one clashing default table can break many cells.
	var reasons []string
	cellsBy := map[string][]string{}
	for _, p := range Profiles {
		for _, s := range append([]Source{0}, Sources[:]...) {
			if s != 0 && !s.Allows(p) {
				continue
			}
			r := resolve(c.tables, chain(p, s))
			if err := r.CPU.Validate(); err != nil {
				reason := fmt.Sprintf("%v (governor from %s, epp from %s)", err, r.Origins.Governor, r.Origins.EPP)
				if _, seen := cellsBy[reason]; !seen {
					reasons = append(reasons, reason)
				}
				cellsBy[reason] = append(cellsBy[reason], cellName(p, s))
			}
			c.cells[p][s] = r
		}
	}
	for _, reason := range reasons {
		errs = append(errs, fmt.Errorf("%s: %s", strings.Join(cellsBy[reason], ", "), reason))
	}
	if len(errs) > 0 {
		return Config{}, errors.Join(errs...)
	}
	return c, nil
}

func cellName(p Profile, s Source) string {
	if s == 0 {
		return p.String() + " with battery_aware off"
	}
	return p.String() + " on " + s.String()
}

// resolve fills each setting from the first user table in the chain that
// sets it, else from the first built-in one. The built-in default table sets
// everything, so every setting is found.
func resolve(user map[TableKey]CPUPatch, chain []TableKey) Resolved {
	var r Resolved
	r.CPU.Governor, r.Origins.Governor = pick(user, chain, func(p CPUPatch) *Governor { return p.Governor })
	r.CPU.EPP, r.Origins.EPP = pick(user, chain, func(p CPUPatch) *EPP { return p.EPP })
	r.CPU.Boost, r.Origins.Boost = pick(user, chain, func(p CPUPatch) *bool { return p.Boost })
	r.CPU.MinFreq, r.Origins.MinFreq = pick(user, chain, func(p CPUPatch) *MinFreq { return p.MinFreq })
	r.CPU.MaxFreq, r.Origins.MaxFreq = pick(user, chain, func(p CPUPatch) *MaxFreq { return p.MaxFreq })
	return r
}

func pick[T any](user map[TableKey]CPUPatch, chain []TableKey, field func(CPUPatch) *T) (T, Origin) {
	for _, layer := range []struct {
		tables  map[TableKey]CPUPatch
		builtIn bool
	}{{user, false}, {builtinTables, true}} {
		for _, k := range chain {
			if v := field(layer.tables[k]); v != nil {
				return *v, Origin{Table: k, BuiltIn: layer.builtIn}
			}
		}
	}
	panic("core: the built-in default table is incomplete")
}

// Tables yields the user's tables in canonical order (see TableKeys).
func (c Config) Tables() iter.Seq2[TableKey, CPUPatch] {
	return func(yield func(TableKey, CPUPatch) bool) {
		for _, k := range TableKeys {
			if patch, ok := c.tables[k]; ok && !yield(k, patch.clone()) {
				return
			}
		}
	}
}

// Resolved returns the settings for running profile p on source s, with
// their origins, honouring BatteryAware. The firmware must run p on s.
func (c Config) Resolved(p Profile, s Source) Resolved {
	if !s.valid() || !s.Allows(p) {
		panic(fmt.Sprintf("core: the firmware never runs %s on %s", p, s))
	}
	if !c.BatteryAware {
		s = 0
	}
	return c.cells[p][s]
}

// CPU returns the settings for running profile p on source s, honouring
// BatteryAware. The firmware must run p on s.
func (c Config) CPU(p Profile, s Source) CPUSettings { return c.Resolved(p, s).CPU }

// DefaultConfig is the built-in tables alone, so pwrd behaves like the stock
// system out of the box.
func DefaultConfig() Config {
	c, err := NewConfig(true, true, nil)
	if err != nil {
		panic(err)
	}
	return c
}
