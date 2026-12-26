// SPDX-License-Identifier: GPL-3.0-or-later

package core

import (
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"
)

var (
	genProfile = rapid.SampledFrom(Profiles[:])
	genSource  = rapid.SampledFrom(Sources[:])
)

// genPatch draws a patch; complete patches set every setting, as the
// default table must.
func genPatch(t *rapid.T, complete bool) CPUPatch {
	set := func(name string) bool { return complete || rapid.Bool().Draw(t, name) }
	var p CPUPatch
	if set("setGov") {
		p.Governor = new(rapid.SampledFrom([]Governor{Powersave, GovernorPerformance}).Draw(t, "gov"))
	}
	if set("setEPP") {
		p.EPP = new(rapid.SampledFrom([]EPP{EPPPerformance, EPPBalancePerformance, EPPBalancePower, EPPPower}).Draw(t, "epp"))
	}
	if set("setBoost") {
		p.Boost = new(rapid.Bool().Draw(t, "boost"))
	}
	if set("setMin") {
		p.MinFreq = new(rapid.SampledFrom([]MinFreq{MinLowest, MinLowestNonlinear}).Draw(t, "min"))
	}
	if set("setMax") {
		p.MaxFreq = new(rapid.SampledFrom([]MaxFreq{MaxHardware, {khz: 3_000_000}, {khz: 4_500_000}}).Draw(t, "max"))
	}
	if set("setTemp") {
		p.MaxTemp = new(rapid.SampledFrom([]MaxTemp{MaxTempDefault, {celsius: 65}, {celsius: 80}}).Draw(t, "temp"))
	}
	return p
}

// genTables draws a few tables, some of them unreachable, and a default
// table that is usually complete.
func genTables(t *rapid.T) map[TableKey]CPUPatch {
	keys := rapid.SliceOfNDistinct(rapid.SampledFrom(TableKeys[1:]), 0, 6, rapid.ID).Draw(t, "keys")
	tables := make(map[TableKey]CPUPatch, len(keys)+1)
	for _, k := range keys {
		tables[k] = genPatch(t, false)
	}
	tables[TableKey{}] = genPatch(t, rapid.IntRange(0, 9).Draw(t, "completeDefault") > 0)
	return tables
}

// genConfig draws a valid config.
var genConfig = rapid.Custom(func(t *rapid.T) *Config {
	tables := genTables(t)
	for k := range tables {
		if !k.reachable() {
			delete(tables, k)
		}
	}
	c, err := NewConfig(rapid.Bool().Draw(t, "batteryAware"), rapid.Bool().Draw(t, "remember"), tables)
	if err != nil {
		return nil
	}
	return &c
}).Filter(func(c *Config) bool { return c != nil })

// genMemory draws a profile remembered for some sources, each one a profile
// the source runs.
var genMemory = rapid.Custom(func(t *rapid.T) Memory {
	var m Memory
	for _, s := range Sources {
		if p := genProfile.Draw(t, "remembered"); rapid.Bool().Draw(t, "remember") && s.Allows(p) {
			m, _ = m.With(s, p)
		}
	}
	return m
})

// machine drives State through random sequences of every input, playing the
// shell's part (writing the desired profile) as one of the actions.
type machine struct {
	s   State
	now time.Time
}

func (m *machine) Check(t *rapid.T) {
	d := m.s.Desired()
	holds := m.s.Holds()
	wantProfile := m.s.Selected()
	for _, h := range holds {
		if h.Hold.Kind == HoldPowerSaver {
			wantProfile = LowPower
			break
		}
		wantProfile = Performance
	}
	if d.Profile != wantProfile {
		t.Fatalf("Desired.Profile = %s, want %s (holds %v)", d.Profile, wantProfile, holds)
	}
	if d.Running != m.s.Source().Running(m.s.Written()) || !slices.Contains(m.s.Source().Available(), d.Running) {
		t.Fatalf("Running %s not the firmware rule for %s on %s", d.Running, m.s.Written(), m.s.Source())
	}
	if err := d.CPU.Validate(); err != nil {
		t.Fatalf("Desired.CPU invalid: %v", err)
	}
	wantApplied := !m.s.Override().IsEmpty() && len(holds) == 0 && m.s.Written() == m.s.Selected()
	if d.OverrideApplied != wantApplied {
		t.Fatalf("OverrideApplied = %v, want %v", d.OverrideApplied, wantApplied)
	}
	if !d.OverrideApplied && d.CPU != m.s.Config().CPU(d.Running, m.s.Source()) {
		t.Fatal("CPU differs from the mapping without an override")
	}
	seen := map[Cookie]bool{}
	for _, h := range holds {
		if h.Cookie == 0 || seen[h.Cookie] {
			t.Fatalf("bad cookie %d", h.Cookie)
		}
		seen[h.Cookie] = true
	}
}

// genObservation draws a reading; with manual, the profile file may hold a
// value pwrd didn't write.
func (m *machine) genObservation(t *rapid.T, manual bool) Observation {
	obs := Observation{Profile: m.s.Written(), Source: genSource.Draw(t, "source")}
	obs.ChargerRefused = obs.Source == Battery && rapid.Bool().Draw(t, "refused")
	if manual {
		obs.Profile = genProfile.Draw(t, "profile")
	}
	return obs
}

func (m *machine) Observe(t *rapid.T) {
	obs := m.genObservation(t, rapid.Bool().Draw(t, "manual"))
	m.observe(t, obs, time.Duration(rapid.IntRange(0, 3000).Draw(t, "ms"))*time.Millisecond)
}

// Settle holds one power reading through the debounce, as the engine's
// wake-up does: random readings alone rarely stay stable long enough.
func (m *machine) Settle(t *rapid.T) {
	obs := m.genObservation(t, false)
	m.observe(t, obs, 0)
	obs.Profile = m.s.Written()
	m.observe(t, obs, SourceDebounce)
}

// observe folds obs in after the time step and checks every rule a reading
// must follow.
func (m *machine) observe(t *rapid.T, obs Observation, step time.Duration) {
	m.now = m.now.Add(step)
	before := m.s
	s, eff := m.s.Observe(obs, m.now)
	settled := s.pending == nil
	if eff.MemoryChanged != (s.Memory() != before.Memory()) {
		t.Fatalf("MemoryChanged = %v, memory %+v -> %+v", eff.MemoryChanged, before.Memory(), s.Memory())
	}
	if eff.MemoryChanged {
		if want, err := before.Memory().With(s.Source(), obs.Profile); err != nil || s.Memory() != want || !settled {
			t.Fatalf("remembered %+v for a choice of %s on %s (settled %v)", s.Memory(), obs.Profile, s.Source(), settled)
		}
	}
	if obs.Profile != before.Written() {
		if s.Selected() != obs.Profile {
			t.Fatalf("chose %s, selected %s", obs.Profile, s.Selected())
		}
		if len(s.Holds()) != 0 || !s.Override().IsEmpty() || len(eff.Released) != len(before.Holds()) {
			t.Fatal("manual change kept holds or override")
		}
	}
	// The cause changes exactly on a manual choice or on restoring the
	// profile remembered for a new source, unless the user chose during the
	// debounce.
	remembered, restore := before.Memory().Get(s.Source())
	restore = restore && s.Source() != before.Source() && before.Config().RememberProfile && !before.pending.chosen
	wantCause := before.SelectionCause()
	switch {
	case obs.Profile != before.Written():
		wantCause = Cause{Kind: CauseExternal}
	case restore:
		wantCause = Cause{Kind: CauseRemembered}
		if s.Selected() != remembered {
			t.Fatalf("restored %s, remembered %s", s.Selected(), remembered)
		}
	}
	if cause := s.SelectionCause(); cause != wantCause {
		t.Fatalf("cause %+v -> %+v, want %+v", before.SelectionCause(), cause, wantCause)
	}
	if s.Source() != before.Source() && !s.Override().IsEmpty() {
		t.Fatal("source change kept the override")
	}
	if s.Source() == before.Source() && s.Selected() != before.Selected() && obs.Profile == before.Written() {
		t.Fatal("a power reading without a source change changed the selection")
	}
	if s.ChargerRefused() && s.Source() != Battery {
		t.Fatalf("charger refused on %s", s.Source())
	}
	if !s.WakeAt().IsZero() && !s.WakeAt().After(m.now) {
		t.Fatalf("WakeAt %v not after now %v", s.WakeAt(), m.now)
	}
	// Never left waiting without a wake-up to end it.
	if s.FirmwareSettled() != s.WakeAt().IsZero() {
		t.Fatalf("settled %v, WakeAt %v", s.FirmwareSettled(), s.WakeAt())
	}
	if s.FirmwareSettled() && (obs.Profile != before.Written() || s.pending != nil) {
		t.Fatal("settled right after a profile or charger change")
	}
	m.s = s
}

func (m *machine) Write(t *rapid.T) {
	m.s = m.s.ProfileWritten(m.s.Desired().Profile, m.now)
	if m.s.Written() != m.s.Desired().Profile {
		t.Fatal("write did not converge")
	}
	if m.s.FirmwareSettled() || !m.s.WakeAt().After(m.now) {
		t.Fatalf("settled right after a profile write, or no wake-up: %v", m.s.WakeAt())
	}
}

func (m *machine) SetProfile(t *rapid.T) {
	p := genProfile.Draw(t, "profile")
	c := Caller{Interface: "test.Iface", Client: rapid.SampledFrom([]string{"a[1]", "b[2]"}).Draw(t, "client")}
	s, _, err := m.s.SetProfile(p, c)
	if err != nil || s.Selected() != p || len(s.Holds()) != 0 || !s.Override().IsEmpty() {
		t.Fatalf("SetProfile(%s): %v", p, err)
	}
	if s.SelectionCause() != (Cause{Kind: CauseCall, Caller: c}) {
		t.Fatalf("SetProfile caused by %+v", s.SelectionCause())
	}
	m.s = s
}

func (m *machine) AddHold(t *rapid.T) {
	kind := rapid.SampledFrom([]HoldKind{HoldPowerSaver, HoldPerformance}).Draw(t, "kind")
	owner := rapid.SampledFrom([]string{":1.1", ":1.2"}).Draw(t, "owner")
	s, _, err := m.s.AddHold(Hold{Kind: kind, Owner: owner})
	if (err == nil) != m.s.Source().Allows(kind.Profile()) {
		t.Fatalf("AddHold(%s) on %s: %v", kind, m.s.Source(), err)
	}
	m.s = s
}

func (m *machine) ReleaseHold(t *rapid.T) {
	holds := m.s.Holds()
	if len(holds) == 0 {
		t.Skip("no holds")
	}
	h := rapid.SampledFrom(holds).Draw(t, "hold")
	s, eff, err := m.s.ReleaseHold(h.Cookie)
	if err != nil || len(eff.Released) != 1 || len(s.Holds()) != len(holds)-1 {
		t.Fatalf("ReleaseHold: %v", err)
	}
	m.s = s
}

func (m *machine) ReleaseOwner(t *rapid.T) {
	owner := rapid.SampledFrom([]string{":1.1", ":1.2"}).Draw(t, "owner")
	s, _ := m.s.ReleaseOwner(owner)
	for _, h := range s.Holds() {
		if h.Hold.Owner == owner {
			t.Fatal("owner's hold kept")
		}
	}
	m.s = s
}

func (m *machine) SetOverride(t *rapid.T) {
	if s, err := m.s.SetOverride(genPatch(t, false)); err == nil {
		m.s = s
	}
}

func (m *machine) ClearOverride(t *rapid.T) { m.s = m.s.ClearOverride() }

func (m *machine) ReplaceConfig(t *rapid.T) {
	m.s, _ = m.s.ReplaceConfig(*genConfig.Draw(t, "config"))
}

func TestStateMachine(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		obs := Observation{Profile: genProfile.Draw(t, "profile"), Source: genSource.Draw(t, "source")}
		m := &machine{s: Start(*genConfig.Draw(t, "config"), genMemory.Draw(t, "memory"), obs), now: t0}
		t.Repeat(rapid.StateMachineActions(m))
	})
}
