// SPDX-License-Identifier: GPL-3.0-or-later

package core

import (
	"errors"
	"fmt"
	"iter"
	"maps"
	"slices"
	"strings"
)

// Origins holds the table each CPU setting comes from.
type Origins struct {
	Governor, EPP, Boost, MinFreq, MaxFreq, MaxTemp TableKey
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

	tables map[TableKey]CPUPatch
	// cells is indexed by profile, then source. Source 0 is the source-less
	// cell, read when BatteryAware is off. Cells the firmware never runs
	// stay zero.
	cells [len(Profiles) + 1][len(Sources) + 1]Resolved
}

// NewConfig validates the tables and resolves every cell the firmware runs.
// The default table must set every setting, so that every cell resolves
// completely; the others are partial. A profile's table is rejected if no
// source it matches runs that profile, since it could never take effect.
// Every cell, source-less ones included, must resolve to valid settings
// whatever batteryAware is, so toggling it can't produce an invalid config.
func NewConfig(batteryAware, rememberProfile bool, tables map[TableKey]CPUPatch) (Config, error) {
	c := Config{BatteryAware: batteryAware, RememberProfile: rememberProfile, tables: make(map[TableKey]CPUPatch, len(tables))}
	var errs []error
	// In key order, so the errors are too.
	for _, k := range slices.SortedFunc(maps.Keys(tables), TableKey.compare) {
		switch {
		case !k.valid():
			errs = append(errs, fmt.Errorf("invalid table %d.%d", uint8(k.Profile), uint8(k.Source)))
		case !k.reachable():
			errs = append(errs, fmt.Errorf("%s: the firmware never runs %s on %s", k, k.Profile, sourceNamesOf(k.Source.matches())))
		default:
			c.tables[k] = tables[k].clone()
		}
	}
	if missing := c.tables[TableKey{}].missing(); len(missing) > 0 {
		errs = append(errs, fmt.Errorf("default: %s missing; the default table must set every setting", strings.Join(missing, ", ")))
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

func sourceNamesOf(sources []Source) string {
	names := make([]string, len(sources))
	for i, s := range sources {
		names[i] = s.String()
	}
	return strings.Join(names, " or ")
}

func cellName(p Profile, s Source) string {
	if s == 0 {
		return p.String() + " with battery_aware off"
	}
	return p.String() + " on " + s.String()
}

// resolve fills each setting from the first table in the chain that sets it.
// Every chain ends with the default table, which sets everything.
func resolve(tables map[TableKey]CPUPatch, chain []TableKey) Resolved {
	var r Resolved
	r.CPU.Governor, r.Origins.Governor = pick(tables, chain, func(p CPUPatch) *Governor { return p.Governor })
	r.CPU.EPP, r.Origins.EPP = pick(tables, chain, func(p CPUPatch) *EPP { return p.EPP })
	r.CPU.Boost, r.Origins.Boost = pick(tables, chain, func(p CPUPatch) *bool { return p.Boost })
	r.CPU.MinFreq, r.Origins.MinFreq = pick(tables, chain, func(p CPUPatch) *MinFreq { return p.MinFreq })
	r.CPU.MaxFreq, r.Origins.MaxFreq = pick(tables, chain, func(p CPUPatch) *MaxFreq { return p.MaxFreq })
	r.CPU.MaxTemp, r.Origins.MaxTemp = pick(tables, chain, func(p CPUPatch) *MaxTemp { return p.MaxTemp })
	return r
}

func pick[T any](tables map[TableKey]CPUPatch, chain []TableKey, field func(CPUPatch) *T) (T, TableKey) {
	for _, k := range chain {
		if v := field(tables[k]); v != nil {
			return *v, k
		}
	}
	panic("core: config built outside NewConfig: incomplete default table")
}

// Tables yields the tables in canonical order (see TableKeys).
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
