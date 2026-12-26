// SPDX-License-Identifier: GPL-3.0-or-later

package core

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"
)

// SourceDebounce is how long a new power reading (source and refused
// charger) must stay unchanged before it counts. USB-C takes about 1 s to
// bring both signals up.
const SourceDebounce = 2 * time.Second

// How long the firmware gets to rewrite its limits after a change pwrd didn't
// make. pwrd hears of an Fn+Q press about 30 ms before the rewrite, which takes
// about 40 ms. After a slim-tip plug-in the last one comes about 2.5 s later.
const (
	ProfileReset = time.Second
	ChargerReset = 3 * time.Second
)

// Observation is one reading of the inputs.
type Observation struct {
	// Profile is the platform profile file's value: the selected mode.
	Profile Profile
	// Source is the power source as read, before debouncing.
	Source Source
	// ChargerRefused: a charger is plugged in but the firmware refused it
	// as too weak, so Source is Battery. It changes nothing pwrd decides;
	// it is reported so the user can be told.
	ChargerRefused bool
}

// power is the part of an observation that is debounced.
type power struct {
	source  Source
	refused bool
}

func (o Observation) power() power { return power{o.Source, o.ChargerRefused} }

// Released is a hold that a transition removed.
type Released struct {
	Cookie Cookie
	Hold   Hold
}

// Effects reports what a transition did that the shell must act on, beyond
// applying Desired.
type Effects struct {
	// Released lists holds removed by this transition, so holders can be told.
	Released []Released
	// MemoryChanged: the per-source memory changed and must be saved.
	MemoryChanged bool
	// OverrideDropped: the override was cleared because the config it applied
	// to changed and it no longer validates.
	OverrideDropped error
	// WakeAt, when not zero, is when Observe must run again even without an
	// event, to commit a pending source change or once the firmware has
	// rewritten its limits.
	WakeAt time.Time
}

// Desired is what the shell must make true.
type Desired struct {
	// Profile is the value the profile file must hold: the effective hold's
	// profile while a hold exists, the manual selection otherwise.
	Profile Profile
	// Running is what the firmware runs with the file's current value.
	Running Profile
	// CPU is the settings for Running on the current source, override included.
	CPU CPUSettings
	// OverrideApplied reports whether CPU includes the override.
	OverrideApplied bool
}

// pending is a power reading waiting out the debounce.
type pending struct {
	power power
	since time.Time
	// chosen: a manual choice was made since the reading left the settled
	// one. It outranks the profile remembered for the new source.
	chosen bool
}

// State is everything pwrd decides from. It is a value: every method returns
// a new State and leaves the receiver unchanged. Build one with Start.
type State struct {
	config Config
	memory Memory

	// selected is the manual selection, and cause what made it.
	selected Profile
	cause    Cause
	// written is the value known to be in the profile file: last observed,
	// or last written successfully.
	written Profile
	// source and refused are the debounced power reading; pending is a
	// different reading waiting out the debounce.
	source  Source
	refused bool
	pending *pending
	// resetEnd is when the firmware is done rewriting its limits after a
	// profile or charger change pwrd didn't make; zero when it is.
	resetEnd time.Time

	holds      map[Cookie]Hold
	lastCookie Cookie

	override CPUPatch
}

// ErrInvalid wraps argument errors from commands.
var ErrInvalid = errors.New("invalid argument")

// Start builds the initial state from the first reading. The source counts at
// once, since there is no previous one, and no rule fires. If remembering is
// on and a profile is remembered for the source, it becomes the selection;
// otherwise the firmware's current mode is kept.
func Start(cfg Config, mem Memory, obs Observation) State {
	s := State{config: cfg, memory: mem, selected: obs.Profile, written: obs.Profile, source: obs.Source, refused: obs.ChargerRefused}
	if p, ok := mem.Get(obs.Source); ok && cfg.RememberProfile {
		s.selected, s.cause = p, Cause{Kind: CauseRemembered}
	}
	return s
}

// Observe folds in a new reading taken at now.
//
// A power reading that differs from the current one counts once it has been
// stable for SourceDebounce. If the source changed, the override is cleared,
// and the profile remembered for the new source, if any, becomes the
// selection, unless the user chose one during the debounce. A change of the
// refused charger alone changes nothing else.
//
// A profile file value other than the one pwrd knows is a manual change (the
// firmware never writes the file): it becomes the selection, releases every
// hold and clears the override. It is folded in after the power reading,
// which says what source the choice was made on.
//
// After either change the firmware rewrites its limits, so Observe asks to run
// again once it is done.
func (s State) Observe(obs Observation, now time.Time) (State, Effects) {
	var wakeAt time.Time
	switch reading := obs.power(); {
	case reading == (power{s.source, s.refused}):
		if s.pending != nil {
			s.pending = nil
			s = s.resetUntil(now.Add(ChargerReset))
		}
	case s.pending == nil || s.pending.power != reading:
		s.pending = &pending{power: reading, since: now, chosen: s.pending != nil && s.pending.chosen}
		s = s.resetUntil(now.Add(ChargerReset))
		wakeAt = now.Add(SourceDebounce)
	case now.Sub(s.pending.since) >= SourceDebounce:
		chosen := s.pending.chosen
		s.pending = nil
		s.refused = reading.refused
		if reading.source != s.source {
			s.source = reading.source
			s.override = CPUPatch{}
			if p, ok := s.memory.Get(s.source); ok && s.config.RememberProfile && !chosen {
				s.selected, s.cause = p, Cause{Kind: CauseRemembered}
			}
		}
	default:
		wakeAt = s.pending.since.Add(SourceDebounce)
	}

	var eff Effects
	if obs.Profile != s.written {
		s.written = obs.Profile
		s, eff = s.manual(obs.Profile, Cause{Kind: CauseExternal})
		s = s.resetUntil(now.Add(ProfileReset))
	}
	if !now.Before(s.resetEnd) {
		s.resetEnd = time.Time{}
	} else if wakeAt.IsZero() || s.resetEnd.Before(wakeAt) {
		wakeAt = s.resetEnd
	}
	eff.WakeAt = wakeAt
	return s, eff
}

// resetUntil extends the wait for the firmware to t.
func (s State) resetUntil(t time.Time) State {
	if t.After(s.resetEnd) {
		s.resetEnd = t
	}
	return s
}

// SetProfile makes p the manual selection, as a user's choice through a
// D-Bus call. It releases every hold and clears the override.
func (s State) SetProfile(p Profile, c Caller) (State, Effects, error) {
	if !p.valid() {
		return s, Effects{}, fmt.Errorf("%w: profile %d", ErrInvalid, p)
	}
	s, eff := s.manual(p, Cause{Kind: CauseCall, Caller: c})
	return s, eff, nil
}

// manual records a manual choice of p.
func (s State) manual(p Profile, c Cause) (State, Effects) {
	var eff Effects
	s.selected, s.cause = p, c
	s.override = CPUPatch{}
	s, eff.Released = s.releaseAll()
	// Remember only a choice made on a settled source, and only a mode that
	// source runs: a choice made mid-transition belongs to neither source.
	if s.pending != nil {
		pend := *s.pending // copied: older States share it
		pend.chosen = true
		s.pending = &pend
	} else if s.config.RememberProfile && s.source.Allows(p) {
		if old, _ := s.memory.Get(s.source); old != p {
			s.memory, _ = s.memory.With(s.source, p)
			eff.MemoryChanged = true
		}
	}
	return s, eff
}

// ProfileWritten records that the shell wrote p to the profile file.
func (s State) ProfileWritten(p Profile) State {
	s.written = p
	return s
}

// ErrUnavailable is returned when holding a profile the current source
// doesn't let the firmware run.
var ErrUnavailable = errors.New("profile not available on the current power source")

// AddHold adds a hold. Its profile must be available on the current source;
// once taken, a hold survives source changes.
func (s State) AddHold(h Hold) (State, Cookie, error) {
	if h.Kind != HoldPowerSaver && h.Kind != HoldPerformance {
		return s, 0, fmt.Errorf("%w: hold kind %d", ErrInvalid, h.Kind)
	}
	if !s.source.Allows(h.Kind.Profile()) {
		return s, 0, fmt.Errorf("hold %s: %w", h.Kind, ErrUnavailable)
	}
	s.lastCookie++
	if s.lastCookie == 0 {
		s.lastCookie++
	}
	c := s.lastCookie
	s.holds = maps.Clone(s.holds)
	if s.holds == nil {
		s.holds = map[Cookie]Hold{}
	}
	s.holds[c] = h
	return s, c, nil
}

// ErrNoHold is returned for an unknown cookie.
var ErrNoHold = errors.New("no hold with this cookie")

// ReleaseHold removes one hold.
func (s State) ReleaseHold(c Cookie) (State, Effects, error) {
	h, ok := s.holds[c]
	if !ok {
		return s, Effects{}, fmt.Errorf("%w: %d", ErrNoHold, c)
	}
	s.holds = maps.Clone(s.holds)
	delete(s.holds, c)
	return s, Effects{Released: []Released{{c, h}}}, nil
}

// ReleaseOwner removes every hold of an owner that vanished.
func (s State) ReleaseOwner(owner string) (State, Effects) {
	var eff Effects
	for _, c := range slices.Sorted(maps.Keys(s.holds)) {
		if s.holds[c].Owner == owner {
			eff.Released = append(eff.Released, Released{c, s.holds[c]})
		}
	}
	if len(eff.Released) > 0 {
		s.holds = maps.Clone(s.holds)
		for _, r := range eff.Released {
			delete(s.holds, r.Cookie)
		}
	}
	return s, eff
}

// ReleaseAllHolds removes every hold.
func (s State) ReleaseAllHolds() (State, Effects) {
	var eff Effects
	s, eff.Released = s.releaseAll()
	return s, eff
}

func (s State) releaseAll() (State, []Released) {
	var out []Released
	for _, c := range slices.Sorted(maps.Keys(s.holds)) {
		out = append(out, Released{c, s.holds[c]})
	}
	s.holds = nil
	return s, out
}

// SetOverride sets temporary CPU settings over the mapped ones. They must
// validate on top of the mapping for the manual selection, which they belong
// to. During a hold the override waits.
func (s State) SetOverride(p CPUPatch) (State, error) {
	if p.IsEmpty() {
		return s, fmt.Errorf("%w: empty override", ErrInvalid)
	}
	if _, err := p.Apply(s.selectionMapped()); err != nil {
		return s, fmt.Errorf("%w: override: %w", ErrInvalid, err)
	}
	s.override = p
	return s, nil
}

// ClearOverride removes the override.
func (s State) ClearOverride() State {
	s.override = CPUPatch{}
	return s
}

// ReplaceConfig switches to a new config. The override is kept if it still
// validates against the new mapping, and dropped otherwise.
func (s State) ReplaceConfig(cfg Config) (State, Effects) {
	var eff Effects
	s.config = cfg
	if !s.override.IsEmpty() {
		if _, err := s.override.Apply(s.selectionMapped()); err != nil {
			s.override = CPUPatch{}
			eff.OverrideDropped = err
		}
	}
	return s, eff
}

// effectiveHold returns the hold in effect: power-saver if any power-saver
// hold exists, performance otherwise.
func (s State) effectiveHold() (HoldKind, bool) {
	var kind HoldKind
	for _, h := range s.holds {
		if h.Kind == HoldPowerSaver {
			return HoldPowerSaver, true
		}
		kind = h.Kind
	}
	return kind, kind != 0
}

// selectionMapped is the configured CPU settings for the manual selection on
// the current source: what the override applies to.
func (s State) selectionMapped() CPUSettings {
	return s.config.CPU(s.source.Running(s.selected), s.source)
}

// Desired computes what the shell must apply. CPU follows the profile file's
// current value, which is what the firmware runs, not the value about to be
// written. The override applies once no hold is in effect and the file holds
// the selection.
func (s State) Desired() Desired {
	running := s.source.Running(s.written)
	d := Desired{Profile: s.selected, Running: running, CPU: s.config.CPU(running, s.source)}
	if k, ok := s.effectiveHold(); ok {
		d.Profile = k.Profile()
		return d
	}
	if !s.override.IsEmpty() && s.written == s.selected {
		// Validated against this mapping by SetOverride or ReplaceConfig, and
		// every change of selection or source clears the override.
		cpu, err := s.override.Apply(d.CPU)
		if err != nil {
			panic(fmt.Sprintf("core: the override no longer fits its mapping: %v", err))
		}
		d.CPU, d.OverrideApplied = cpu, true
	}
	return d
}

// FirmwareSettled reports whether the firmware is done rewriting its limits,
// as it does on every profile and charger change. Until then a limit may
// still be reset after it is read, and writing one could collide.
func (s State) FirmwareSettled() bool { return s.resetEnd.IsZero() }

// Accessors for status reporting.

func (s State) Config() Config    { return s.config }
func (s State) Memory() Memory    { return s.memory }
func (s State) Selected() Profile { return s.selected }

// SelectionCause is what made the manual selection.
func (s State) SelectionCause() Cause { return s.cause }
func (s State) Written() Profile      { return s.written }
func (s State) Source() Source        { return s.source }

// ChargerRefused reports, debounced, whether the firmware refused the
// charger plugged in.
func (s State) ChargerRefused() bool { return s.refused }
func (s State) Override() CPUPatch   { return s.override }

// Holds returns the holds by cookie, in cookie order.
func (s State) Holds() []Released {
	var out []Released
	for _, c := range slices.Sorted(maps.Keys(s.holds)) {
		out = append(out, Released{c, s.holds[c]})
	}
	return out
}
