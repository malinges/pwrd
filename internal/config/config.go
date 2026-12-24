// SPDX-License-Identifier: GPL-3.0-or-later

// Package config converts between pwrd.toml text and core.Config. It is the
// parse boundary: text is decoded strictly, then turned into validated values.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"strings"

	"github.com/pelletier/go-toml/v2"

	"github.com/malinges/pwrd/internal/core"
)

// Version is the config format version this package reads and writes.
const Version = 1

type file struct {
	Version         *int                `toml:"version"`
	BatteryAware    *bool               `toml:"battery_aware"`
	RememberProfile *bool               `toml:"remember_profile"`
	Profiles        map[string]tableDTO `toml:"profiles"`
}

// tableDTO is a profile's main table and its source tables. A
// "default" source table is an unknown key: it would be a second spelling
// of the main table.
type tableDTO struct {
	patchDTO

	Battery     *patchDTO `toml:"battery"`
	USBCRefused *patchDTO `toml:"usb-c-refused"`
	Charger     *patchDTO `toml:"charger"`
	USBC        *patchDTO `toml:"usb-c"`
	SlimTip     *patchDTO `toml:"slim-tip"`
}

type patchDTO struct {
	Governor *string `toml:"governor"`
	EPP      *string `toml:"epp"`
	Boost    *bool   `toml:"boost"`
	MinFreq  *string `toml:"min_freq"`
	MaxFreq  any     `toml:"max_freq"`
}

// Parse decodes and validates pwrd.toml. Unknown keys are errors. Every
// table is partial: settings it leaves out are inherited (see pwrd.toml(5)).
func Parse(text []byte) (core.Config, error) {
	var f file
	dec := toml.NewDecoder(bytes.NewReader(text))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		var strict *toml.StrictMissingError
		if errors.As(err, &strict) {
			return core.Config{}, fmt.Errorf("unknown keys:\n%s", strict.String())
		}
		return core.Config{}, err
	}
	if f.Version == nil {
		return core.Config{}, errors.New("version: missing")
	}
	if *f.Version != Version {
		return core.Config{}, fmt.Errorf("version %d: only version %d is supported", *f.Version, Version)
	}

	defaults := core.DefaultConfig()
	batteryAware, remember := defaults.BatteryAware, defaults.RememberProfile
	if f.BatteryAware != nil {
		batteryAware = *f.BatteryAware
	}
	if f.RememberProfile != nil {
		remember = *f.RememberProfile
	}

	tables := map[core.TableKey]core.CPUPatch{}
	var errs []error
	for name, dto := range f.Profiles {
		scope, err := core.ParseProfileScope(name)
		if err != nil {
			errs = append(errs, fmt.Errorf("profiles.%s: %w", name, err))
			continue
		}
		for _, t := range []struct {
			source core.SourceScope
			dto    *patchDTO
		}{
			{core.DefaultSource, &dto.patchDTO},
			{core.OnBattery, dto.Battery},
			{core.OnUSBCRefused, dto.USBCRefused},
			{core.OnCharger, dto.Charger},
			{core.OnUSBC, dto.USBC},
			{core.OnSlimTip, dto.SlimTip},
		} {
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
	return core.NewConfig(batteryAware, remember, tables)
}

func (d patchDTO) isEmpty() bool {
	return d.Governor == nil && d.EPP == nil && d.Boost == nil && d.MinFreq == nil && d.MaxFreq == nil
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
		v, err := parseMaxFreq(d.MaxFreq)
		errs = append(errs, err)
		p.MaxFreq = &v
	}
	return p, errors.Join(errs...)
}

// parseMaxFreq accepts "max" or an integer kHz value.
func parseMaxFreq(v any) (core.MaxFreq, error) {
	switch v := v.(type) {
	case string:
		if v != "max" {
			return core.MaxFreq{}, fmt.Errorf("max_freq %q: want \"max\" or an integer in kHz", v)
		}
		return core.MaxHardware, nil
	case int64:
		if v <= 0 || v > 1<<32-1 {
			return core.MaxFreq{}, fmt.Errorf("max_freq %d: out of range", v)
		}
		return core.MaxKHz(uint32(v))
	default:
		return core.MaxFreq{}, fmt.Errorf("max_freq: want \"max\" or an integer in kHz, got %T", v)
	}
}

const header = `# pwrd configuration. See pwrd.toml(5).
# Written by pwrd: comments are lost when pwrd rewrites this file after an API
# change. "pwrctl config edit" saves your text as is.
`

// Format renders c in canonical form: the user's tables only, in the order
// of core.TableKeys. Parse(Format(c)) equals c.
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
	if p.Governor != nil {
		fmt.Fprintf(b, "governor = %q\n", p.Governor.String())
	}
	if p.EPP != nil {
		fmt.Fprintf(b, "epp = %q\n", p.EPP.String())
	}
	if p.Boost != nil {
		fmt.Fprintf(b, "boost = %t\n", *p.Boost)
	}
	if p.MinFreq != nil {
		fmt.Fprintf(b, "min_freq = %q\n", p.MinFreq.String())
	}
	if p.MaxFreq != nil {
		if khz, ok := p.MaxFreq.KHz(); ok {
			fmt.Fprintf(b, "max_freq = %d\n", khz)
		} else {
			b.WriteString("max_freq = \"max\"\n")
		}
	}
}
