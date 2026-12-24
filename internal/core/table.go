// SPDX-License-Identifier: GPL-3.0-or-later

package core

import (
	"cmp"
	"fmt"
)

// ProfileScope is the profile a config table applies to: one profile, or
// DefaultProfile for all of them.
type ProfileScope uint8

// DefaultProfile is the scope of the default tables, which apply to every profile.
const DefaultProfile ProfileScope = 0

// ForProfile returns the scope of p's own tables.
func ForProfile(p Profile) ProfileScope { return ProfileScope(p) }

// Profile returns the profile, and false for DefaultProfile.
func (s ProfileScope) Profile() (Profile, bool) { return Profile(s), s != DefaultProfile }

func (s ProfileScope) String() string {
	if s == DefaultProfile {
		return "default"
	}
	return Profile(s).String()
}

func (s ProfileScope) valid() bool { return s == DefaultProfile || Profile(s).valid() }

// ParseProfileScope parses "default" or a profile name.
func ParseProfileScope(name string) (ProfileScope, error) {
	if name == "default" {
		return DefaultProfile, nil
	}
	p, err := ParseProfile(name)
	return ForProfile(p), err
}

// ProfileScopes lists every profile scope in canonical order: default, then
// the profiles in firmware order.
var ProfileScopes = [...]ProfileScope{DefaultProfile, ForProfile(LowPower), ForProfile(Balanced), ForProfile(Performance), ForProfile(MaxPower), ForProfile(Custom)}

// SourceScope is the power-source condition of a config table. The zero
// value, DefaultSource, has none: it is the table named after the profile
// alone. The scopes form a tree, spelled as nested tables: battery, and
// charger with its children charger.usb-c and charger.slim-tip.
type SourceScope uint8

const (
	DefaultSource SourceScope = iota
	OnBattery
	// OnCharger matches both chargers that supply power: USB-C and slim-tip.
	OnCharger
	OnUSBC
	OnSlimTip
	numSourceScopes
)

// SourceScopes lists the named source scopes, DefaultSource excluded, in canonical order.
var SourceScopes = [...]SourceScope{OnBattery, OnCharger, OnUSBC, OnSlimTip}

var sourceScopeNames = [...]string{
	OnBattery: "battery",
	OnCharger: "charger",
	OnUSBC:    "charger.usb-c",
	OnSlimTip: "charger.slim-tip",
}

func (s SourceScope) String() string {
	if s == DefaultSource {
		return "default"
	}
	if s < numSourceScopes {
		return sourceScopeNames[s]
	}
	return fmt.Sprintf("SourceScope(%d)", uint8(s))
}

// matches lists the sources a table of this scope applies to.
func (s SourceScope) matches() []Source {
	switch s {
	case DefaultSource:
		return Sources[:]
	case OnBattery:
		return []Source{Battery}
	case OnCharger:
		return []Source{USBC, SlimTip}
	case OnUSBC:
		return []Source{USBC}
	case OnSlimTip:
		return []Source{SlimTip}
	}
	return nil
}

// TableKey names one config table, such as default, balanced or
// balanced.battery.
type TableKey struct {
	Profile ProfileScope
	Source  SourceScope
}

func (k TableKey) String() string {
	if k.Source == DefaultSource {
		return k.Profile.String()
	}
	return k.Profile.String() + "." + k.Source.String()
}

// TableKeys lists every table key in canonical order: each profile scope,
// default first, followed by its source tables.
var TableKeys = func() []TableKey {
	var out []TableKey
	for _, p := range ProfileScopes {
		out = append(out, TableKey{p, DefaultSource})
		for _, s := range SourceScopes {
			out = append(out, TableKey{p, s})
		}
	}
	return out
}()

func (k TableKey) compare(o TableKey) int {
	return cmp.Or(cmp.Compare(k.Profile, o.Profile), cmp.Compare(k.Source, o.Source))
}

func (k TableKey) valid() bool { return k.Profile.valid() && k.Source < numSourceScopes }

// reachable reports whether the firmware ever runs a profile this table
// applies to on a source it matches. Default tables always are.
func (k TableKey) reachable() bool {
	p, ok := k.Profile.Profile()
	if !ok {
		return true
	}
	for _, s := range k.Source.matches() {
		if s.Allows(p) {
			return true
		}
	}
	return false
}

// sourceLevels lists the source scopes that apply on s, closest first. The
// zero Source stands for no source at all: only DefaultSource applies.
func sourceLevels(s Source) []SourceScope {
	switch s {
	case Battery:
		return []SourceScope{OnBattery, DefaultSource}
	case USBC:
		return []SourceScope{OnUSBC, OnCharger, DefaultSource}
	case SlimTip:
		return []SourceScope{OnSlimTip, OnCharger, DefaultSource}
	}
	return []SourceScope{DefaultSource}
}

// chain lists the tables that apply to p on s, highest precedence first: the
// closer source wins, and at each source level the profile's own table comes
// before the default one.
func chain(p Profile, s Source) []TableKey {
	var out []TableKey
	for _, src := range sourceLevels(s) {
		out = append(out, TableKey{ForProfile(p), src}, TableKey{DefaultProfile, src})
	}
	return out
}

// CellTable is the most specific table for p on s: the one to edit to change
// that cell alone.
func CellTable(p Profile, s Source) TableKey { return chain(p, s)[0] }
