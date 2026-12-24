// SPDX-License-Identifier: GPL-3.0-or-later

package core

// CauseKind is what made the manual selection.
type CauseKind uint8

const (
	// CauseStartup: pwrd started and kept the firmware's mode.
	CauseStartup CauseKind = iota
	// CauseRemembered: the profile remembered for the power source was
	// restored, at startup or on a source change.
	CauseRemembered
	// CauseExternal: the profile file changed outside pwrd, by Fn+Q or
	// another program; the two look the same.
	CauseExternal
	// CauseCall: a D-Bus call, which Cause.Caller names.
	CauseCall
)

var causeNames = [...]string{"startup", "remembered", "external", "call"}

func (k CauseKind) String() string { return causeNames[k] }

// Caller identifies a D-Bus call that made a selection.
type Caller struct {
	// Interface is the D-Bus interface the call came through.
	Interface string
	// Client describes the calling program for people, such as
	// "powerprofilesctl[4242]"; pwrd doesn't interpret it.
	Client string
}

// Cause is what made the manual selection. Caller is set for CauseCall only.
type Cause struct {
	Kind   CauseKind
	Caller Caller
}
