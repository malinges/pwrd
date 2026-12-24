// SPDX-License-Identifier: GPL-3.0-or-later

package core

// HoldKind is a profile that can be held. Following ppd, only power-saving and
// performance can be.
type HoldKind uint8

const (
	HoldPowerSaver HoldKind = iota + 1
	HoldPerformance
)

// Profile returns the platform profile written while the hold is in effect.
func (k HoldKind) Profile() Profile {
	if k == HoldPowerSaver {
		return LowPower
	}
	return Performance
}

func (k HoldKind) String() string { return k.Profile().String() }

// Cookie identifies a hold. Zero is never issued.
type Cookie uint32

// Hold is a program's temporary request for a profile.
type Hold struct {
	Kind          HoldKind
	Reason        string
	ApplicationID string
	// Owner is the holder's identity (its unique bus name). The hold is
	// released when the owner vanishes.
	Owner string
	// Interface is the D-Bus interface the hold was taken on, where its
	// release must be announced.
	Interface string
}
