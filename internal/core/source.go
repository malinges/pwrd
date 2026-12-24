// SPDX-License-Identifier: GPL-3.0-or-later

package core

import "fmt"

// Source is the power source the firmware runs from. The zero value is not valid.
type Source uint8

const (
	// Battery: no charger supplies power.
	Battery Source = iota + 1
	// USBCRefused: a USB-C charger is connected but too weak, and the firmware
	// runs on battery. Battery rules apply; it is distinct so status can say why.
	USBCRefused
	// USBC: a USB-C charger supplies power, and the slim-tip charger is absent.
	USBC
	// SlimTip: the full-power slim-tip charger supplies power, with or without USB-C.
	SlimTip
)

// Sources lists every source.
var Sources = [...]Source{Battery, USBCRefused, USBC, SlimTip}

var sourceNames = [...]string{
	Battery:     "battery",
	USBCRefused: "usb-c-refused",
	USBC:        "usb-c",
	SlimTip:     "slim-tip",
}

func (s Source) String() string {
	if s.valid() {
		return sourceNames[s]
	}
	return fmt.Sprintf("Source(%d)", uint8(s))
}

func (s Source) valid() bool { return s >= Battery && s <= SlimTip }

// ParseSource parses a source name.
func ParseSource(name string) (Source, error) {
	for _, s := range Sources {
		if sourceNames[s] == name {
			return s, nil
		}
	}
	return 0, fmt.Errorf("unknown power source %q", name)
}

// MarshalText implements encoding.TextMarshaler.
func (s Source) MarshalText() ([]byte, error) {
	if !s.valid() {
		return nil, fmt.Errorf("invalid source %d", uint8(s))
	}
	return []byte(sourceNames[s]), nil
}

// UnmarshalText implements encoding.TextUnmarshaler.
func (s *Source) UnmarshalText(b []byte) error {
	v, err := ParseSource(string(b))
	if err != nil {
		return err
	}
	*s = v
	return nil
}

// Allows reports whether the firmware runs p on this source. Only the slim-tip
// charger allows every mode; everything else allows low-power and balanced.
func (s Source) Allows(p Profile) bool {
	return s == SlimTip || p == LowPower || p == Balanced
}

// Available lists the profiles the source allows, in firmware order.
func (s Source) Available() []Profile {
	var out []Profile
	for _, p := range Profiles {
		if s.Allows(p) {
			out = append(out, p)
		}
	}
	return out
}

// Running is the profile the firmware runs when written is selected on this
// source: written if allowed, balanced otherwise. The profile file only shows
// the selection, so this mirrors the firmware's rule.
func (s Source) Running(written Profile) Profile {
	if s.Allows(written) {
		return written
	}
	return Balanced
}

// Tier is the CPU-mapping column a source uses. A refused USB-C charger runs
// as battery.
type Tier uint8

const (
	TierBattery Tier = iota
	TierUSBC
	TierSlimTip
	numTiers
)

// Tiers lists every tier.
var Tiers = [...]Tier{TierBattery, TierUSBC, TierSlimTip}

var tierNames = [...]string{TierBattery: "battery", TierUSBC: "usb-c", TierSlimTip: "slim-tip"}

func (t Tier) String() string {
	if t < numTiers {
		return tierNames[t]
	}
	return fmt.Sprintf("Tier(%d)", uint8(t))
}

// ParseTier parses a tier name, as used for per-source config tables.
func ParseTier(name string) (Tier, error) {
	for _, t := range Tiers {
		if tierNames[t] == name {
			return t, nil
		}
	}
	return 0, fmt.Errorf("unknown power source %q (want battery, usb-c or slim-tip)", name)
}

// Tier returns the CPU-mapping column for this source.
func (s Source) Tier() Tier {
	switch s {
	case USBC:
		return TierUSBC
	case SlimTip:
		return TierSlimTip
	default:
		return TierBattery
	}
}

// allows reports whether some source of this tier lets the firmware run p.
func (t Tier) allows(p Profile) bool {
	return t == TierSlimTip || p == LowPower || p == Balanced
}
