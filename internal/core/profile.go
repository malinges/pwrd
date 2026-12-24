// SPDX-License-Identifier: GPL-3.0-or-later

// Package core is pwrd's functional core: the domain values and the pure rules
// that turn observations and commands into the settings to apply. It does no I/O.
package core

import "fmt"

// Profile is a platform profile, one of the firmware's five modes.
// The zero value is not a valid profile.
type Profile uint8

const (
	LowPower Profile = iota + 1
	Balanced
	Performance
	MaxPower
	Custom
)

// Profiles lists every profile in the firmware's order.
var Profiles = [...]Profile{LowPower, Balanced, Performance, MaxPower, Custom}

var profileNames = [...]string{
	LowPower:    "low-power",
	Balanced:    "balanced",
	Performance: "performance",
	MaxPower:    "max-power",
	Custom:      "custom",
}

func (p Profile) String() string {
	if p.valid() {
		return profileNames[p]
	}
	return fmt.Sprintf("Profile(%d)", uint8(p))
}

func (p Profile) valid() bool { return p >= LowPower && p <= Custom }

// ParseProfile parses a platform profile name as sysfs spells it.
func ParseProfile(s string) (Profile, error) {
	for _, p := range Profiles {
		if profileNames[p] == s {
			return p, nil
		}
	}
	return 0, fmt.Errorf("unknown platform profile %q", s)
}

// MarshalText implements encoding.TextMarshaler.
func (p Profile) MarshalText() ([]byte, error) {
	if !p.valid() {
		return nil, fmt.Errorf("invalid profile %d", uint8(p))
	}
	return []byte(profileNames[p]), nil
}

// UnmarshalText implements encoding.TextUnmarshaler.
func (p *Profile) UnmarshalText(b []byte) error {
	v, err := ParseProfile(string(b))
	if err != nil {
		return err
	}
	*p = v
	return nil
}
