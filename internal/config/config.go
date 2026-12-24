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
	Version           *int                  `toml:"version"`
	BatteryAware      *bool                 `toml:"battery_aware"`
	RememberPerSource *bool                 `toml:"remember_per_source"`
	Profiles          map[string]profileDTO `toml:"profiles"`
}

type profileDTO struct {
	Governor *string `toml:"governor"`
	EPP      *string `toml:"epp"`
	Boost    *bool   `toml:"boost"`
	MinFreq  *string `toml:"min_freq"`
	MaxFreq  any     `toml:"max_freq"`

	Battery *patchDTO `toml:"battery"`
	USBC    *patchDTO `toml:"usb-c"`
	SlimTip *patchDTO `toml:"slim-tip"`
}

type patchDTO struct {
	Governor *string `toml:"governor"`
	EPP      *string `toml:"epp"`
	Boost    *bool   `toml:"boost"`
	MinFreq  *string `toml:"min_freq"`
	MaxFreq  any     `toml:"max_freq"`
}

// Parse decodes and validates pwrd.toml. Unknown keys are errors. Profiles
// left out keep their built-in defaults; a profile that is present must set
// all five base settings.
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
	batteryAware, remember := defaults.BatteryAware, defaults.RememberPerSource
	if f.BatteryAware != nil {
		batteryAware = *f.BatteryAware
	}
	if f.RememberPerSource != nil {
		remember = *f.RememberPerSource
	}

	profiles := make(map[core.Profile]core.ProfileCPU, len(core.Profiles))
	for _, p := range core.Profiles {
		profiles[p] = defaults.Profile(p)
	}
	var errs []error
	for name, dto := range f.Profiles {
		p, err := core.ParseProfile(name)
		if err != nil {
			errs = append(errs, fmt.Errorf("profiles.%s: %w", name, err))
			continue
		}
		pc, err := dto.toCore()
		if err != nil {
			errs = append(errs, fmt.Errorf("profiles.%s: %w", name, err))
			continue
		}
		profiles[p] = pc
	}
	if len(errs) > 0 {
		return core.Config{}, errors.Join(errs...)
	}
	return core.NewConfig(batteryAware, remember, profiles)
}

func (d profileDTO) toCore() (core.ProfileCPU, error) {
	base := patchDTO{Governor: d.Governor, EPP: d.EPP, Boost: d.Boost, MinFreq: d.MinFreq, MaxFreq: d.MaxFreq}
	patch, err := base.toCore()
	if err != nil {
		return core.ProfileCPU{}, err
	}
	if patch.Governor == nil || patch.EPP == nil || patch.Boost == nil || patch.MinFreq == nil || patch.MaxFreq == nil {
		return core.ProfileCPU{}, errors.New("governor, epp, boost, min_freq and max_freq are all required")
	}
	pc := core.ProfileCPU{Base: core.CPUSettings{
		Governor: *patch.Governor, EPP: *patch.EPP, Boost: *patch.Boost, MinFreq: *patch.MinFreq, MaxFreq: *patch.MaxFreq,
	}}
	for _, t := range []struct {
		tier core.Tier
		dto  *patchDTO
	}{{core.TierBattery, d.Battery}, {core.TierUSBC, d.USBC}, {core.TierSlimTip, d.SlimTip}} {
		if t.dto == nil {
			continue
		}
		patch, err := t.dto.toCore()
		if err != nil {
			return core.ProfileCPU{}, fmt.Errorf("%s: %w", t.tier, err)
		}
		if pc.ByTier == nil {
			pc.ByTier = map[core.Tier]core.CPUPatch{}
		}
		pc.ByTier[t.tier] = patch
	}
	return pc, nil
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

const header = `# pwrd configuration. See pwrd.toml(5) and docs/design.md.
# Written by pwrd: comments are lost when pwrd rewrites this file after an API
# change. "pwrctl config edit" saves your text as is.
`

// Format renders c in canonical form: every setting explicit, profiles in
// firmware order. Parse(Format(c)) equals c.
func Format(c core.Config) []byte {
	var b strings.Builder
	b.WriteString(header)
	fmt.Fprintf(&b, "\nversion = %d\nbattery_aware = %t\nremember_per_source = %t\n", Version, c.BatteryAware, c.RememberPerSource)
	for _, p := range core.Profiles {
		pc := c.Profile(p)
		fmt.Fprintf(&b, "\n[profiles.%s]\n", p)
		writeSettings(&b, pc.Base)
		for _, t := range core.Tiers {
			patch, ok := pc.ByTier[t]
			if !ok {
				continue
			}
			fmt.Fprintf(&b, "\n[profiles.%s.%s]\n", p, t)
			writePatch(&b, patch)
		}
	}
	return []byte(b.String())
}

func writeSettings(b *strings.Builder, s core.CPUSettings) {
	writePatch(b, core.CPUPatch{Governor: &s.Governor, EPP: &s.EPP, Boost: &s.Boost, MinFreq: &s.MinFreq, MaxFreq: &s.MaxFreq})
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
