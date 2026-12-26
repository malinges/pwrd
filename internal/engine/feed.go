// SPDX-License-Identifier: GPL-3.0-or-later

package engine

import (
	"sync"

	"github.com/malinges/pwrd/internal/core"
)

// Status is a snapshot of everything the API reports.
type Status struct {
	Desired  core.Desired
	Selected core.Profile
	// SelectionCause is what made Selected.
	SelectionCause core.Cause
	Written        core.Profile
	Source         core.Source
	// ChargerRefused is debounced, like Source.
	ChargerRefused bool
	// Power is the reading Source comes from.
	Power     PowerReading
	Available []core.Profile
	Override  core.CPUPatch
	Holds     []core.Released
	Config    core.Config
	// ConfigText is the config as saved; Revision is its hex SHA-256.
	ConfigText []byte
	Revision   string
	// LastError is the last reconcile failure, empty after a success.
	LastError string
	// CPUNotManaged says why the CPU settings aren't applied (the cpufreq
	// driver isn't in a mode pwrd manages), empty when they are.
	CPUNotManaged string
	// MaxTempNotManaged says why the temperature cap isn't applied, empty
	// when it is or when there is none.
	MaxTempNotManaged string
}

// Feed delivers status to one consumer without ever blocking the engine:
// the latest status replaces the previous one, and C signals that there is
// something to Take. Released holds accumulate until taken, so none is lost;
// each hold is released once, so they are bounded by the holds ever taken.
type Feed struct {
	c        chan struct{}
	mu       sync.Mutex
	status   Status
	released []core.Released
}

func newFeed() *Feed { return &Feed{c: make(chan struct{}, 1)} }

// C receives a value when there is something new to Take.
func (f *Feed) C() <-chan struct{} { return f.c }

// Take returns the latest status and the holds released since the last Take.
func (f *Feed) Take() (Status, []core.Released) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.released
	f.released = nil
	return f.status, r
}

func (f *Feed) put(s Status, released []core.Released) {
	f.mu.Lock()
	f.status = s
	f.released = append(f.released, released...)
	f.mu.Unlock()
	select {
	case f.c <- struct{}{}:
	default:
	}
}

func (e *Engine) status() Status {
	st := Status{
		Desired:        e.s.Desired(),
		Selected:       e.s.Selected(),
		SelectionCause: e.s.SelectionCause(),
		Written:        e.s.Written(),
		Source:         e.s.Source(),
		ChargerRefused: e.s.ChargerRefused(),
		Power:          e.power,
		Available:      e.s.Source().Available(),
		Override:       e.s.Override(),
		Holds:          e.s.Holds(),
		Config:         e.s.Config(),
		ConfigText:     e.configText,
		Revision:       e.revision,
	}
	if e.lastErr != nil {
		st.LastError = e.lastErr.Error()
	}
	if e.cpuUnmanaged != nil {
		st.CPUNotManaged = e.cpuUnmanaged.Error()
	}
	if e.tempUnmanaged != nil {
		st.MaxTempNotManaged = e.tempUnmanaged.Error()
	}
	return st
}

func (e *Engine) publish() {
	st := e.status()
	for _, f := range e.feeds {
		f.put(st, e.released)
	}
	e.released = nil
}
