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

func genPatch(t *rapid.T) CPUPatch {
	var p CPUPatch
	if rapid.Bool().Draw(t, "setGov") {
		g := rapid.SampledFrom([]Governor{Powersave, GovernorPerformance}).Draw(t, "gov")
		p.Governor = &g
	}
	if rapid.Bool().Draw(t, "setEPP") {
		e := rapid.SampledFrom([]EPP{EPPDefault, EPPPerformance, EPPBalancePerformance, EPPBalancePower, EPPPower}).Draw(t, "epp")
		p.EPP = &e
	}
	if rapid.Bool().Draw(t, "setBoost") {
		b := rapid.Bool().Draw(t, "boost")
		p.Boost = &b
	}
	if rapid.Bool().Draw(t, "setMin") {
		m := rapid.SampledFrom([]MinFreq{MinLowest, MinLowestNonlinear}).Draw(t, "min")
		p.MinFreq = &m
	}
	if rapid.Bool().Draw(t, "setMax") {
		m := rapid.SampledFrom([]MaxFreq{MaxHardware, {khz: 3_000_000}, {khz: 4_500_000}}).Draw(t, "max")
		p.MaxFreq = &m
	}
	return p
}

// genTables draws a few tables, some of them unreachable.
func genTables(t *rapid.T) map[TableKey]CPUPatch {
	keys := rapid.SliceOfNDistinct(rapid.SampledFrom(TableKeys), 0, 6, rapid.ID).Draw(t, "keys")
	tables := make(map[TableKey]CPUPatch, len(keys))
	for _, k := range keys {
		tables[k] = genPatch(t)
	}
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

func (m *machine) Observe(t *rapid.T) {
	obs := Observation{Profile: m.s.Written(), Source: genSource.Draw(t, "source")}
	manual := rapid.Bool().Draw(t, "manual")
	if manual {
		obs.Profile = genProfile.Draw(t, "profile")
	}
	m.now = m.now.Add(time.Duration(rapid.IntRange(0, 3000).Draw(t, "ms")) * time.Millisecond)
	before := m.s
	s, eff := m.s.Observe(obs, m.now)
	if obs.Profile != before.Written() {
		if len(s.Holds()) != 0 || !s.Override().IsEmpty() || len(eff.Released) != len(before.Holds()) {
			t.Fatal("manual change kept holds or override")
		}
	}
	if s.Source() != before.Source() && !s.Override().IsEmpty() {
		t.Fatal("source change kept the override")
	}
	if !eff.WakeAt.IsZero() && !eff.WakeAt.After(m.now) {
		t.Fatalf("WakeAt %v not after now %v", eff.WakeAt, m.now)
	}
	m.s = s
}

func (m *machine) Write(t *rapid.T) {
	m.s = m.s.ProfileWritten(m.s.Desired().Profile)
	if m.s.Written() != m.s.Desired().Profile {
		t.Fatal("write did not converge")
	}
}

func (m *machine) SetProfile(t *rapid.T) {
	p := genProfile.Draw(t, "profile")
	s, _, err := m.s.SetProfile(p)
	if err != nil || s.Selected() != p || len(s.Holds()) != 0 || !s.Override().IsEmpty() {
		t.Fatalf("SetProfile(%s): %v", p, err)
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
	if s, err := m.s.SetOverride(genPatch(t)); err == nil {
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
		m := &machine{s: Start(*genConfig.Draw(t, "config"), Memory{}, obs), now: t0}
		t.Repeat(rapid.StateMachineActions(m))
	})
}
