// SPDX-License-Identifier: GPL-3.0-or-later

package core

import (
	"errors"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

func at(sec float64) time.Time { return t0.Add(time.Duration(sec * float64(time.Second))) }

// settle feeds a reading until its source counts.
func settle(t *testing.T, s State, obs Observation, start float64) State {
	t.Helper()
	s, _ = s.Observe(obs, at(start))
	for !s.WakeAt().IsZero() {
		s, _ = s.Observe(obs, s.WakeAt())
	}
	if s.Source() != obs.Source {
		t.Fatalf("source %s did not settle", obs.Source)
	}
	return s
}

func TestStartKeepsFirmwareModeWithoutMemory(t *testing.T) {
	s := Start(ppdConfig(), Memory{}, Observation{Profile: Custom, Source: SlimTip})
	if d := s.Desired(); d.Profile != Custom || d.Running != Custom {
		t.Errorf("Desired = %+v", d)
	}
	if c := s.SelectionCause(); c != (Cause{Kind: CauseStartup}) {
		t.Errorf("SelectionCause = %+v", c)
	}
}

func TestStartAppliesMemory(t *testing.T) {
	mem, _ := Memory{}.With(Battery, LowPower)
	s := Start(ppdConfig(), mem, Observation{Profile: Balanced, Source: Battery})
	if got := s.Desired().Profile; got != LowPower {
		t.Errorf("Desired.Profile = %s, want low-power", got)
	}
	if c := s.SelectionCause(); c != (Cause{Kind: CauseRemembered}) {
		t.Errorf("SelectionCause = %+v", c)
	}
	cfg := ppdConfig()
	cfg.RememberProfile = false
	s = Start(cfg, mem, Observation{Profile: Balanced, Source: Battery})
	if got := s.Desired().Profile; got != Balanced {
		t.Errorf("memory applied with remember_profile off: %s", got)
	}
	if c := s.SelectionCause(); c != (Cause{Kind: CauseStartup}) {
		t.Errorf("SelectionCause with remember_profile off = %+v", c)
	}
}

func TestRunningFollowsFirmwareRule(t *testing.T) {
	s := Start(ppdConfig(), Memory{}, Observation{Profile: Custom, Source: SlimTip})
	s = settle(t, s, Observation{Profile: Custom, Source: Battery}, 0)
	d := s.Desired()
	if d.Profile != Custom || d.Running != Balanced {
		t.Errorf("custom on battery: %+v", d)
	}
	if d.CPU.EPP != EPPBalancePower {
		t.Errorf("CPU follows running balanced on battery: EPP %s", d.CPU.EPP)
	}
}

func TestDebounce(t *testing.T) {
	s := Start(ppdConfig(), Memory{}, Observation{Profile: Balanced, Source: SlimTip})
	s, _ = s.Observe(Observation{Profile: Balanced, Source: USBC}, at(0))
	if want := at(0).Add(SourceDebounce); !s.WakeAt().Equal(want) {
		t.Fatalf("WakeAt = %v, want %v", s.WakeAt(), want)
	}
	// A flap back cancels the pending change: only the firmware's rewrite is
	// waited for.
	s, _ = s.Observe(Observation{Profile: Balanced, Source: SlimTip}, at(1))
	if !s.WakeAt().Equal(at(1).Add(ChargerReset)) || s.Source() != SlimTip {
		t.Fatalf("flap: source %s, wake %v", s.Source(), s.WakeAt())
	}
	// A change restarts the clock; it counts after 2 s, not before.
	s, _ = s.Observe(Observation{Profile: Balanced, Source: Battery}, at(2))
	s, _ = s.Observe(Observation{Profile: Balanced, Source: Battery}, at(3.9))
	if s.Source() != SlimTip || !s.WakeAt().Equal(at(4)) {
		t.Fatalf("early: source %s, wake %v", s.Source(), s.WakeAt())
	}
	// A different reading while pending restarts the debounce.
	s, _ = s.Observe(Observation{Profile: Balanced, Source: USBC}, at(3.95))
	if !s.WakeAt().Equal(at(3.95).Add(SourceDebounce)) {
		t.Fatalf("restart: wake %v", s.WakeAt())
	}
	s, _ = s.Observe(Observation{Profile: Balanced, Source: USBC}, at(5.95))
	if s.Source() != USBC {
		t.Fatalf("source = %s, want usb-c", s.Source())
	}
}

// The firmware rewrites its limits after a profile change, whoever makes it,
// and after a charger change.
func TestFirmwareSettled(t *testing.T) {
	type step struct {
		sec     float64
		obs     Observation
		settled bool
		wake    float64 // 0 for none
	}
	bal, low := Observation{Profile: Balanced, Source: SlimTip}, Observation{Profile: LowPower, Source: SlimTip}
	lowBat := Observation{Profile: LowPower, Source: Battery}
	balBat := Observation{Profile: Balanced, Source: Battery}
	for name, steps := range map[string][]step{
		"Fn+Q":                 {{0, low, false, 2}, {1, low, false, 2}, {2, low, true, 0}},
		"Fn+Q twice":           {{0, low, false, 2}, {1, bal, false, 3}, {2, bal, false, 3}, {3, bal, true, 0}},
		"charger":              {{0, balBat, false, 2}, {2, balBat, false, 4}, {4, balBat, true, 0}},
		"charger back at once": {{0, balBat, false, 2}, {1, bal, false, 5}, {4, bal, false, 5}, {5, bal, true, 0}},
		"charger, then Fn+Q":   {{0, balBat, false, 2}, {1.5, lowBat, false, 2}, {2, lowBat, false, 4}, {4, lowBat, true, 0}},
		"Fn+Q after a charger": {{0, balBat, false, 2}, {2, balBat, false, 4}, {3.5, lowBat, false, 5.5}, {5.5, lowBat, true, 0}},
	} {
		t.Run(name, func(t *testing.T) {
			s := Start(ppdConfig(), Memory{}, bal)
			if !s.FirmwareSettled() {
				t.Fatal("not settled at startup")
			}
			for _, st := range steps {
				s, _ = s.Observe(st.obs, at(st.sec))
				var wake time.Time
				if st.wake != 0 {
					wake = at(st.wake)
				}
				if s.FirmwareSettled() != st.settled || !s.WakeAt().Equal(wake) {
					t.Fatalf("at %v s: settled %v, wake %v; want %v, %v", st.sec, s.FirmwareSettled(), s.WakeAt(), st.settled, wake)
				}
			}
		})
	}
	s := Start(ppdConfig(), Memory{}, bal)
	s, _, _ = s.SetProfile(LowPower, Caller{})
	s = s.ProfileWritten(LowPower, at(0))
	if s.FirmwareSettled() || !s.WakeAt().Equal(at(2)) {
		t.Errorf("after pwrd's own write: settled %v, wake %v", s.FirmwareSettled(), s.WakeAt())
	}
	if s, _ = s.Observe(low, at(2)); !s.FirmwareSettled() {
		t.Error("not settled after the wait")
	}
}

func TestRememberProfile(t *testing.T) {
	s := Start(ppdConfig(), Memory{}, Observation{Profile: Performance, Source: SlimTip})
	// Unplug: the selection is inherited and not remembered for battery.
	s = settle(t, s, Observation{Profile: Performance, Source: Battery}, 0)
	if _, ok := s.Memory().Get(Battery); ok {
		t.Fatal("inherited selection remembered")
	}
	// Fn+Q on battery: firmware toggles to low-power.
	s, eff := s.Observe(Observation{Profile: LowPower, Source: Battery}, at(10))
	if !eff.MemoryChanged {
		t.Fatal("manual change not remembered")
	}
	// Replug: no memory for slim-tip yet, so the selection stays.
	s = settle(t, s, Observation{Profile: LowPower, Source: SlimTip}, 20)
	if got := s.Desired().Profile; got != LowPower {
		t.Fatalf("replug without memory: %s", got)
	}
	// Choose performance on the charger, unplug, replug.
	s, _, _ = s.SetProfile(Performance, Caller{})
	s = s.ProfileWritten(Performance, t0)
	s = settle(t, s, Observation{Profile: Performance, Source: Battery}, 30)
	if got := s.Desired().Profile; got != LowPower {
		t.Fatalf("battery memory not applied: %s", got)
	}
	s = s.ProfileWritten(LowPower, t0)
	s = settle(t, s, Observation{Profile: LowPower, Source: SlimTip}, 40)
	if got := s.Desired().Profile; got != Performance {
		t.Fatalf("slim-tip memory not applied: %s", got)
	}
}

func TestNoMemoryForDisallowedOrPendingChoice(t *testing.T) {
	s := Start(ppdConfig(), Memory{}, Observation{Profile: Balanced, Source: Battery})
	s, eff, _ := s.SetProfile(Performance, Caller{})
	if eff.MemoryChanged {
		t.Error("performance remembered on battery")
	}
	s = s.ProfileWritten(Performance, t0)
	// Choice while a source change is pending.
	s, _ = s.Observe(Observation{Profile: Performance, Source: SlimTip}, at(0))
	_, eff = s.Observe(Observation{Profile: Custom, Source: SlimTip}, at(1))
	if eff.MemoryChanged {
		t.Error("choice during source transition remembered")
	}
}

// A choice seen in the same reading as a source change is made mid-transition:
// it is remembered for neither source.
func TestChoiceInSameReadingAsSourceChange(t *testing.T) {
	s := Start(ppdConfig(), Memory{}, Observation{Profile: Performance, Source: SlimTip})
	s, eff := s.Observe(Observation{Profile: LowPower, Source: Battery}, at(0))
	if eff.MemoryChanged || s.Memory() != (Memory{}) {
		t.Errorf("remembered: %+v", s.Memory())
	}
	// Back on the settled source in the same reading as a choice: it counts.
	s, eff = s.Observe(Observation{Profile: Performance, Source: SlimTip}, at(1))
	if p, _ := s.Memory().Get(SlimTip); !eff.MemoryChanged || p != Performance {
		t.Errorf("choice on the settled source not remembered: %v", p)
	}
}

// A choice made during the debounce outranks the new source's memory.
func TestChoiceDuringDebounceWins(t *testing.T) {
	mem, _ := Memory{}.With(Battery, Balanced)
	mem, _ = mem.With(USBC, Balanced)
	start := Start(ppdConfig(), mem, Observation{Profile: Performance, Source: SlimTip})
	pending, _ := start.Observe(Observation{Profile: Performance, Source: Battery}, at(0))
	chosen, _ := pending.Observe(Observation{Profile: LowPower, Source: Battery}, at(1))

	s, _ := chosen.Observe(Observation{Profile: LowPower, Source: Battery}, at(2))
	if s.Source() != Battery || s.Desired().Profile != LowPower || s.Memory() != mem {
		t.Errorf("on %s: %s, memory %+v", s.Source(), s.Desired().Profile, s.Memory())
	}
	// It still wins if the reading moves on before settling.
	s = settle(t, chosen, Observation{Profile: LowPower, Source: USBC}, 1.5)
	if got := s.Desired().Profile; got != LowPower {
		t.Errorf("after a second reading: %s", got)
	}
	// The state it was derived from is unchanged: without a choice, memory applies.
	s, _ = pending.Observe(Observation{Profile: Performance, Source: Battery}, at(2))
	if got := s.Desired().Profile; got != Balanced {
		t.Errorf("without a choice: %s, want the remembered balanced", got)
	}
}

// A refused charger is debounced like the source, and changes nothing else:
// the firmware runs on battery either way.
func TestChargerRefused(t *testing.T) {
	mem, _ := Memory{}.With(Battery, LowPower)
	s := Start(ppdConfig(), mem, Observation{Profile: Balanced, Source: Battery})
	s, _, _ = s.SetProfile(Balanced, Caller{})
	s, _ = s.SetOverride(CPUPatch{Boost: new(false)})
	refused := Observation{Profile: Balanced, Source: Battery, ChargerRefused: true}
	s, _ = s.Observe(refused, at(0))
	if s.ChargerRefused() || !s.WakeAt().Equal(at(2)) {
		t.Fatalf("refused counted before the debounce: %v, wake %v", s.ChargerRefused(), s.WakeAt())
	}
	s, _ = s.Observe(refused, at(2))
	if !s.ChargerRefused() {
		t.Fatal("refused not counted after the debounce")
	}
	if s.Override().IsEmpty() || s.Selected() != Balanced || s.Source() != Battery {
		t.Errorf("refused charger changed the state: override %+v, selected %s", s.Override(), s.Selected())
	}
	s, _ = s.Observe(Observation{Profile: Balanced, Source: Battery}, at(3))
	s, _ = s.Observe(Observation{Profile: Balanced, Source: Battery}, at(5))
	if s.ChargerRefused() {
		t.Error("unplugging the refused charger not counted")
	}
}

func TestHolds(t *testing.T) {
	s := Start(ppdConfig(), Memory{}, Observation{Profile: Balanced, Source: SlimTip})
	s, perf, err := s.AddHold(Hold{Kind: HoldPerformance, Owner: ":1.1"})
	if err != nil || perf == 0 {
		t.Fatal(err)
	}
	if got := s.Desired().Profile; got != Performance {
		t.Fatalf("hold: %s", got)
	}
	s, saver, _ := s.AddHold(Hold{Kind: HoldPowerSaver, Owner: ":1.2"})
	if got := s.Desired().Profile; got != LowPower {
		t.Fatalf("power-saver wins: %s", got)
	}
	s, eff, err := s.ReleaseHold(saver)
	if err != nil || len(eff.Released) != 1 || s.Desired().Profile != Performance {
		t.Fatalf("release power-saver: %v %+v %s", err, eff, s.Desired().Profile)
	}
	if _, _, err := s.ReleaseHold(saver); !errors.Is(err, ErrNoHold) {
		t.Fatalf("double release: %v", err)
	}
	s, eff = s.ReleaseOwner(":1.1")
	if len(eff.Released) != 1 || eff.Released[0].Cookie != perf || s.Desired().Profile != Balanced {
		t.Fatalf("owner vanished: %+v %s", eff, s.Desired().Profile)
	}
}

func TestHoldAvailability(t *testing.T) {
	s := Start(ppdConfig(), Memory{}, Observation{Profile: Balanced, Source: USBC})
	if _, _, err := s.AddHold(Hold{Kind: HoldPerformance}); !errors.Is(err, ErrUnavailable) {
		t.Errorf("performance hold on USB-C: %v", err)
	}
	if _, _, err := s.AddHold(Hold{Kind: HoldPowerSaver}); err != nil {
		t.Errorf("power-saver hold on USB-C: %v", err)
	}
	if _, _, err := s.AddHold(Hold{}); !errors.Is(err, ErrInvalid) {
		t.Errorf("zero hold: %v", err)
	}
}

func TestHoldSurvivesUnplug(t *testing.T) {
	s := Start(ppdConfig(), Memory{}, Observation{Profile: Balanced, Source: SlimTip})
	s, _, _ = s.AddHold(Hold{Kind: HoldPerformance})
	s = s.ProfileWritten(Performance, t0)
	s = settle(t, s, Observation{Profile: Performance, Source: Battery}, 0)
	d := s.Desired()
	if d.Profile != Performance || d.Running != Balanced || len(s.Holds()) != 1 {
		t.Errorf("after unplug: %+v, holds %d", d, len(s.Holds()))
	}
}

func TestManualChangeReleasesHolds(t *testing.T) {
	s := Start(ppdConfig(), Memory{}, Observation{Profile: Balanced, Source: SlimTip})
	s, _, _ = s.AddHold(Hold{Kind: HoldPerformance})
	s = s.ProfileWritten(Performance, t0)
	s, eff := s.Observe(Observation{Profile: Custom, Source: SlimTip}, at(0)) // Fn+Q
	if len(eff.Released) != 1 || len(s.Holds()) != 0 || s.Desired().Profile != Custom {
		t.Errorf("Fn+Q during hold: %+v", eff)
	}
	s, _, _ = s.AddHold(Hold{Kind: HoldPerformance})
	_, eff, _ = s.SetProfile(LowPower, Caller{})
	if len(eff.Released) != 1 {
		t.Errorf("SetProfile during hold: %+v", eff)
	}
}

func TestOverride(t *testing.T) {
	s := Start(ppdConfig(), Memory{}, Observation{Profile: Balanced, Source: SlimTip})
	off := false
	s, err := s.SetOverride(CPUPatch{Boost: &off})
	if err != nil {
		t.Fatal(err)
	}
	if d := s.Desired(); d.CPU.Boost || !d.OverrideApplied {
		t.Fatalf("override not applied: %+v", d)
	}
	// A hold suspends it, release resumes it.
	s, c, _ := s.AddHold(Hold{Kind: HoldPerformance})
	if s.Desired().OverrideApplied {
		t.Fatal("override applied during hold")
	}
	s, _, _ = s.ReleaseHold(c)
	if !s.Desired().OverrideApplied {
		t.Fatal("override not resumed")
	}
	// A source change clears it.
	s2 := settle(t, s, Observation{Profile: Balanced, Source: USBC}, 0)
	if !s2.Override().IsEmpty() {
		t.Error("source change kept override")
	}
	// A manual change clears it.
	s3, _ := s.Observe(Observation{Profile: LowPower, Source: SlimTip}, at(0))
	if !s3.Override().IsEmpty() {
		t.Error("manual change kept override")
	}
	// Invalid overrides are refused.
	gov := GovernorPerformance
	if _, err := s.SetOverride(CPUPatch{Governor: &gov}); !errors.Is(err, ErrInvalid) {
		t.Errorf("performance governor over balance EPP: %v", err)
	}
	if _, err := s.SetOverride(CPUPatch{}); !errors.Is(err, ErrInvalid) {
		t.Errorf("empty override: %v", err)
	}
}

func TestOverrideSetDuringHoldWaits(t *testing.T) {
	s := Start(ppdConfig(), Memory{}, Observation{Profile: Balanced, Source: SlimTip})
	s, c, _ := s.AddHold(Hold{Kind: HoldPerformance})
	s = s.ProfileWritten(Performance, t0)
	epp := EPPPower // valid on balanced's powersave governor, invalid on performance's
	s, err := s.SetOverride(CPUPatch{EPP: &epp})
	if err != nil {
		t.Fatalf("override validates against the selection: %v", err)
	}
	if s.Desired().OverrideApplied {
		t.Fatal("pending override applied")
	}
	s, _, _ = s.ReleaseHold(c)
	if s.Desired().OverrideApplied {
		t.Fatal("applied before the selection is written back")
	}
	s = s.ProfileWritten(Balanced, t0)
	if d := s.Desired(); !d.OverrideApplied || d.CPU.EPP != EPPPower {
		t.Fatalf("after release: %+v", d)
	}
}

func TestReplaceConfigDropsInvalidOverride(t *testing.T) {
	s := Start(ppdConfig(), Memory{}, Observation{Profile: Balanced, Source: SlimTip})
	epp := EPPPower
	s, _ = s.SetOverride(CPUPatch{EPP: &epp})
	gov, perf := GovernorPerformance, EPPPerformance
	tables := ppdTables()
	tables[TableKey{ForProfile(Balanced), DefaultSource}] = CPUPatch{Governor: &gov, EPP: &perf}
	delete(tables, TableKey{ForProfile(Balanced), OnBattery})
	cfg, err := NewConfig(true, true, tables)
	if err != nil {
		t.Fatal(err)
	}
	s, eff := s.ReplaceConfig(cfg)
	if eff.OverrideDropped == nil || !s.Override().IsEmpty() {
		t.Errorf("override kept: %+v", eff)
	}
}

func TestStateIsAValue(t *testing.T) {
	s := Start(ppdConfig(), Memory{}, Observation{Profile: Balanced, Source: SlimTip})
	s1, _, _ := s.AddHold(Hold{Kind: HoldPerformance})
	s2, _, _ := s1.AddHold(Hold{Kind: HoldPowerSaver})
	s1.ReleaseAllHolds()
	if len(s.Holds()) != 0 || len(s1.Holds()) != 1 || len(s2.Holds()) != 2 {
		t.Errorf("holds aliased: %d %d %d", len(s.Holds()), len(s1.Holds()), len(s2.Holds()))
	}
}
