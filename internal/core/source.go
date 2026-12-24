// SPDX-License-Identifier: GPL-3.0-or-later

package core

import "fmt"

// Source is the power source the firmware runs from. The zero value is not valid.
type Source uint8

const (
	// Battery: no charger supplies power, possibly because the firmware
	// refused the one plugged in (see Observation.ChargerRefused).
	Battery Source = iota + 1
	// USBC: a USB-C charger supplies power, and the slim-tip charger is absent.
	USBC
	// SlimTip: the full-power slim-tip charger supplies power, with or without USB-C.
	SlimTip
)

// Sources lists every source.
var Sources = [...]Source{Battery, USBC, SlimTip}

var sourceNames = [...]string{
	Battery: "battery",
	USBC:    "usb-c",
	SlimTip: "slim-tip",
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
