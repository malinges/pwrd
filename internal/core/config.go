// SPDX-License-Identifier: GPL-3.0-or-later

package core

import (
	"errors"
	"fmt"
)

// ProfileCPU is one profile's CPU mapping: base settings, plus partial
// overrides for specific tiers.
type ProfileCPU struct {
	Base   CPUSettings
	ByTier map[Tier]CPUPatch
}

// Config is the user's validated intent. Build it with NewConfig; the zero
// value is invalid.
type Config struct {
	// BatteryAware: when false, the CPU mapping always uses the slim-tip
	// tier, as ppd does when battery_aware is off. The firmware's mode
	// restriction still applies.
	BatteryAware bool
	// RememberPerSource: on a source change, write the profile last chosen
	// on the new source.
	RememberPerSource bool

	profiles [len(Profiles) + 1]ProfileCPU
}

// NewConfig validates a CPU mapping. Every profile must be present. A tier
// table is rejected for a profile the tier never runs, since it could never
// take effect: the firmware runs balanced instead.
func NewConfig(batteryAware, rememberPerSource bool, profiles map[Profile]ProfileCPU) (Config, error) {
	c := Config{BatteryAware: batteryAware, RememberPerSource: rememberPerSource}
	var errs []error
	for _, p := range Profiles {
		pc, ok := profiles[p]
		if !ok {
			errs = append(errs, fmt.Errorf("profile %s: missing", p))
			continue
		}
		if err := pc.Base.Validate(); err != nil {
			errs = append(errs, fmt.Errorf("profile %s: %w", p, err))
		}
		for t, patch := range pc.ByTier {
			if t >= numTiers {
				errs = append(errs, fmt.Errorf("profile %s: invalid tier %d", p, t))
				continue
			}
			if !t.allows(p) {
				errs = append(errs, fmt.Errorf("profile %s.%s: the firmware never runs %s on %s", p, t, p, t))
				continue
			}
			if _, err := patch.Apply(pc.Base); err != nil {
				errs = append(errs, fmt.Errorf("profile %s.%s: %w", p, t, err))
			}
		}
		c.profiles[p] = pc
	}
	for p := range profiles {
		if !p.valid() {
			errs = append(errs, fmt.Errorf("invalid profile %d", uint8(p)))
		}
	}
	if len(errs) > 0 {
		return Config{}, errors.Join(errs...)
	}
	return c, nil
}

// Profile returns p's mapping as configured.
func (c Config) Profile(p Profile) ProfileCPU { return c.profiles[p] }

// CPU returns the settings for running profile p on tier t, honouring BatteryAware.
func (c Config) CPU(p Profile, t Tier) CPUSettings {
	if !c.BatteryAware {
		t = TierSlimTip
	}
	pc := c.profiles[p]
	patch, ok := pc.ByTier[t]
	if !ok {
		return pc.Base
	}
	out, err := patch.Apply(pc.Base)
	if err != nil {
		panic(fmt.Sprintf("core: config built outside NewConfig: %v", err))
	}
	return out
}

// DefaultConfig matches ppd's amd_pstate mapping with no frequency cap, so pwrd
// behaves like the stock system out of the box.
func DefaultConfig() Config {
	ptr := func(e EPP) *EPP { return &e }
	lowPower := CPUSettings{Governor: Powersave, EPP: EPPPower, Boost: false, MinFreq: MinLowest}
	balanced := CPUSettings{Governor: Powersave, EPP: EPPBalancePerformance, Boost: true, MinFreq: MinLowestNonlinear}
	perf := CPUSettings{Governor: GovernorPerformance, EPP: EPPPerformance, Boost: true, MinFreq: MinLowestNonlinear}
	c, err := NewConfig(true, true, map[Profile]ProfileCPU{
		LowPower: {Base: lowPower},
		// ppd keys balanced's EPP on UPower's OnBattery, which is false on USB-C.
		Balanced:    {Base: balanced, ByTier: map[Tier]CPUPatch{TierBattery: {EPP: ptr(EPPBalancePower)}}},
		Performance: {Base: perf},
		MaxPower:    {Base: perf},
		Custom:      {Base: perf},
	})
	if err != nil {
		panic(err)
	}
	return c
}
