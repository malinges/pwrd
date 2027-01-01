// SPDX-License-Identifier: GPL-3.0-or-later

// Package config converts between pwrd.toml text and core.Config. It is the
// parse boundary: text is decoded strictly, then turned into validated values.
package config

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/malinges/pwrd/internal/core"
	"github.com/malinges/pwrd/internal/tomlfile"
)

// Version is the config format version this package reads and writes.
const Version = 1

// ExitInvalid is the status pwrd exits with on an invalid config: sysexits.h's
// EX_CONFIG. The unit doesn't restart pwrd on it, since a bad config stays
// bad until someone edits it, and pwrctl doctor reads it as that cause.
const ExitInvalid = 78

// Revision identifies a config file's text, as ConfigRevision reports it:
// the hex SHA-256 of its bytes.
func Revision(text []byte) string {
	sum := sha256.Sum256(text)
	return hex.EncodeToString(sum[:])
}

type file struct {
	Version         *int                `toml:"version"`
	BatteryAware    *bool               `toml:"battery_aware"`
	RememberProfile *bool               `toml:"remember_profile"`
	Profiles        map[string]tableDTO `toml:"profiles"`
}

// tableDTO is a profile's main table and its source tables, nested as the
// source scopes are. A "default" source table is an unknown key: it would
// be a second spelling of the main table.
type tableDTO struct {
	patchDTO

	Battery *patchDTO   `toml:"battery"`
	Charger *chargerDTO `toml:"charger"`
}

type chargerDTO struct {
	patchDTO

	USBC    *patchDTO `toml:"usb-c"`
	SlimTip *patchDTO `toml:"slim-tip"`
}

type patchDTO struct {
	Governor *string `toml:"governor"`
	EPP      *string `toml:"epp"`
	Boost    *bool   `toml:"boost"`
	MinFreq  *string `toml:"min_freq"`
	MaxFreq  any     `toml:"max_freq"`
	MaxTemp  any     `toml:"max_temp"`
}

// Parse decodes and validates pwrd.toml. Every key is required except the
// settings of tables other than [profiles.default], which inherit (see
// pwrd.toml(5)). Unknown keys are errors.
func Parse(text []byte) (core.Config, error) {
	var f file
	if err := tomlfile.Decode(text, Version, &f); err != nil {
		return core.Config{}, err
	}

	var errs []error
	if f.BatteryAware == nil {
		errs = append(errs, errors.New("battery_aware: missing"))
	}
	if f.RememberProfile == nil {
		errs = append(errs, errors.New("remember_profile: missing"))
	}

	tables := map[core.TableKey]core.CPUPatch{}
	for _, name := range slices.Sorted(maps.Keys(f.Profiles)) {
		dto := f.Profiles[name]
		scope, err := core.ParseProfileScope(name)
		if err != nil {
			errs = append(errs, fmt.Errorf("profiles.%s: %w", name, err))
			continue
		}
		for _, t := range dto.tables() {
			// A table with no settings has no effect, and a source table
			// implicitly creates its empty parent: both are dropped.
			if t.dto == nil || t.dto.isEmpty() {
				continue
			}
			key := core.TableKey{Profile: scope, Source: t.source}
			patch, err := t.dto.toCore()
			if err != nil {
				errs = append(errs, fmt.Errorf("profiles.%s: %w", key, err))
				continue
			}
			tables[key] = patch
		}
	}
	if len(errs) > 0 {
		return core.Config{}, errors.Join(errs...)
	}
	return core.NewConfig(*f.BatteryAware, *f.RememberProfile, tables)
}

type sourceTable struct {
	source core.SourceScope
	dto    *patchDTO
}

// tables flattens a profile's nested tables; absent ones are nil.
func (d *tableDTO) tables() []sourceTable {
	out := []sourceTable{{core.DefaultSource, &d.patchDTO}, {core.OnBattery, d.Battery}}
	if c := d.Charger; c != nil {
		out = append(out, sourceTable{core.OnCharger, &c.patchDTO}, sourceTable{core.OnUSBC, c.USBC}, sourceTable{core.OnSlimTip, c.SlimTip})
	}
	return out
}

func (d patchDTO) isEmpty() bool {
	return d.Governor == nil && d.EPP == nil && d.Boost == nil && d.MinFreq == nil && d.MaxFreq == nil && d.MaxTemp == nil
}

func (d patchDTO) toCore() (core.CPUPatch, error) {
	var p core.CPUPatch
	var errs []error
	if d.Governor != nil {
		v, err := core.ParseGovernor(*d.Governor)
		errs = append(errs, err)
		p.Governor = &v
	}
	if d.EPP != nil {
		v, err := core.ParseEPP(*d.EPP)
		errs = append(errs, err)
		p.EPP = &v
	}
	if d.Boost != nil {
		v := *d.Boost
		p.Boost = &v
	}
	if d.MinFreq != nil {
		v, err := core.ParseMinFreq(*d.MinFreq)
		errs = append(errs, err)
		p.MinFreq = &v
	}
	if d.MaxFreq != nil {
		v, err := parseCap("max_freq", d.MaxFreq, "max", "kHz", core.MaxKHz)
		errs = append(errs, err)
		p.MaxFreq = &v
	}
	if d.MaxTemp != nil {
		v, err := parseCap("max_temp", d.MaxTemp, "default", "°C", core.MaxCelsius)
		errs = append(errs, err)
		p.MaxTemp = &v
	}
	return p, errors.Join(errs...)
}

// parseCap accepts uncapped, the word for T's zero value, or an integer in
// unit.
func parseCap[T any](key string, v any, uncapped, unit string, limit func(uint32) (T, error)) (T, error) {
	var zero T
	switch v := v.(type) {
	case string:
		if v != uncapped {
			return zero, fmt.Errorf("%s %q: want %q or an integer in %s", key, v, uncapped, unit)
		}
		return zero, nil
	case int64:
		if v <= 0 || v > math.MaxUint32 {
			return zero, fmt.Errorf("%s %d: out of range", key, v)
		}
		return limit(uint32(v))
	default:
		return zero, fmt.Errorf("%s: want %q or an integer in %s, got %T", key, uncapped, unit, v)
	}
}

const header = `# pwrd configuration. See pwrd.toml(5).
# Written by pwrd: comments are lost when pwrd rewrites this file after an API
# change. "pwrctl config edit" saves your text as is.
`

// Format renders c in canonical form, its tables in the order of
// core.TableKeys. Parse(Format(c)) equals c.
func Format(c core.Config) []byte {
	var b strings.Builder
	b.WriteString(header)
	fmt.Fprintf(&b, "\nversion = %d\nbattery_aware = %t\nremember_profile = %t\n", Version, c.BatteryAware, c.RememberProfile)
	for k, patch := range c.Tables() {
		fmt.Fprintf(&b, "\n[profiles.%s]\n", k)
		writePatch(&b, patch)
	}
	return []byte(b.String())
}

func writePatch(b *strings.Builder, p core.CPUPatch) {
	for _, l := range settingLines(p) {
		b.WriteString(l)
		b.WriteString("\n")
	}
}

// settingLines renders each setting p sets as a "key = value" line, in the
// order governor, epp, boost, min_freq, max_freq, max_temp.
func settingLines(p core.CPUPatch) []string {
	var out []string
	if p.Governor != nil {
		out = append(out, fmt.Sprintf("governor = %q", p.Governor.String()))
	}
	if p.EPP != nil {
		out = append(out, fmt.Sprintf("epp = %q", p.EPP.String()))
	}
	if p.Boost != nil {
		out = append(out, fmt.Sprintf("boost = %t", *p.Boost))
	}
	if p.MinFreq != nil {
		out = append(out, fmt.Sprintf("min_freq = %q", p.MinFreq.String()))
	}
	if p.MaxFreq != nil {
		if khz, ok := p.MaxFreq.KHz(); ok {
			out = append(out, fmt.Sprintf("max_freq = %d", khz))
		} else {
			out = append(out, `max_freq = "max"`)
		}
	}
	if p.MaxTemp != nil {
		if c, ok := p.MaxTemp.Celsius(); ok {
			out = append(out, fmt.Sprintf("max_temp = %d", c))
		} else {
			out = append(out, `max_temp = "default"`)
		}
	}
	return out
}

// FormatResolved renders the settings pwrd applies for each profile on each
// power source that runs it, with the table each setting comes from. Each
// block is named after the most specific table for its cell, the one to
// edit to change that cell alone, but lists the cell's resolved settings.
// With battery_aware off the source makes no difference, so there is one
// block per profile.
func FormatResolved(c core.Config) []byte {
	var b strings.Builder
	b.WriteString("# The CPU settings pwrd applies, resolved from the config.\n")
	if !c.BatteryAware {
		b.WriteString("# battery_aware is off: they are the same on every power source.\n")
	}
	for _, p := range core.Profiles {
		for _, s := range core.Sources {
			if !s.Allows(p) {
				continue
			}
			r := c.Resolved(p, s)
			if c.BatteryAware {
				fmt.Fprintf(&b, "\n[%s]\n", core.CellTable(p, s))
			} else {
				fmt.Fprintf(&b, "\n[%s]\n", p)
			}
			o := r.Origins
			lines := settingLines(r.CPU.Patch())
			for i, origin := range []core.TableKey{o.Governor, o.EPP, o.Boost, o.MinFreq, o.MaxFreq, o.MaxTemp} {
				fmt.Fprintf(&b, "%-30s # from %s\n", lines[i], origin)
			}
			if !c.BatteryAware {
				break
			}
		}
	}
	return []byte(b.String())
}
