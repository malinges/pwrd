// SPDX-License-Identifier: GPL-3.0-or-later

package core

import (
	"testing"

	"pgregory.net/rapid"
)

func celsius(t testing.TB, c uint32) MaxTemp {
	t.Helper()
	m, err := MaxCelsius(c)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestMaxTempText(t *testing.T) {
	for _, s := range []string{"firmware", "50", "65", "100"} {
		m, err := ParseMaxTemp(s)
		if err != nil || m.String() != s {
			t.Errorf("ParseMaxTemp(%q) = %v, %v", s, m, err)
		}
	}
	for _, s := range []string{"0", "6", "49", "-65", "65.5", "65C", "", "max", "99999999999"} {
		if _, err := ParseMaxTemp(s); err == nil {
			t.Errorf("ParseMaxTemp(%q) succeeded", s)
		}
	}
}

func TestTempLimit(t *testing.T) {
	// Each step reads the limit in place, then writes the target if it differs.
	type step struct {
		name string
		read uint32 // 0: what the last step left
		cap  MaxTemp
		want uint32
	}
	cap65, cap70, cap90 := celsius(t, 65), celsius(t, 70), celsius(t, 90)
	for name, steps := range map[string][]step{
		"cap, then restore": {
			{"firmware's", 100, MaxTempFirmware, 100},
			{"cap", 0, cap65, 65},
			{"still capped", 0, cap65, 65},
			{"higher cap", 0, cap70, 70},
			{"no cap", 0, MaxTempFirmware, 100},
		},
		"the firmware resets the limit": {
			{"cap", 100, cap65, 65},
			{"mode change", 100, cap65, 65},
		},
		"a firmware limit below the cap stays": {
			{"cap", 100, cap90, 90},
			{"custom mode", 85, cap90, 85},
			{"no cap", 0, MaxTempFirmware, 85},
			{"another mode", 100, cap90, 90},
		},
		"another program": {
			{"cap", 100, cap65, 65},
			{"raises it", 80, cap65, 65},
			{"lowers it", 60, cap65, 60},
		},
		"started over a cap": {
			// The firmware's limit is unknown until it writes it again.
			{"higher cap", 65, cap70, 65},
			{"mode change", 100, cap70, 70},
		},
	} {
		t.Run(name, func(t *testing.T) {
			var l TempLimit
			var limit uint32
			for _, s := range steps {
				if s.read != 0 {
					limit = s.read
				}
				l = l.Observe(limit)
				if target := l.Target(s.cap); target != limit {
					limit = target
					l = l.Written(target)
				}
				if limit != s.want {
					t.Fatalf("%s: limit %d, want %d (%+v)", s.name, limit, s.want, l)
				}
			}
		})
	}
}

// tempMachine plays the shell and the firmware around a TempLimit. Its model
// of the firmware's limit is what the firmware last set.
type tempMachine struct {
	l        TempLimit
	limit    uint32 // in the hardware
	firmware uint32
}

func (m *tempMachine) Check(*rapid.T) {}

// Firmware sets the limit, as on a mode change. A value equal to pwrd's
// write can't be told from it, so it isn't drawn.
func (m *tempMachine) Firmware(t *rapid.T) {
	c := rapid.Uint32Range(80, 105).Filter(func(c uint32) bool { return c != m.l.written }).Draw(t, "limit")
	m.limit, m.firmware = c, c
}

func (m *tempMachine) Apply(t *rapid.T) {
	limit := MaxTempFirmware
	if rapid.Bool().Draw(t, "capped") {
		limit = MaxTemp{rapid.Uint32Range(minMaxTemp, 110).Draw(t, "cap")}
	}
	m.l = m.l.Observe(m.limit)
	target := m.l.Target(limit)
	want := m.firmware
	if c, ok := limit.Celsius(); ok {
		want = min(c, m.firmware)
	}
	if target != want {
		t.Fatalf("target %d for cap %s over the firmware's %d, want %d", target, limit, m.firmware, want)
	}
	if target != m.limit && rapid.Bool().Draw(t, "writeSucceeds") {
		m.limit = target
		m.l = m.l.Written(target)
	}
	if m.l.Lowered() != (m.limit < m.firmware) {
		t.Fatalf("Lowered = %v with %d in place over the firmware's %d", m.l.Lowered(), m.limit, m.firmware)
	}
	if again := m.l.Observe(m.limit); again != m.l || again.Target(limit) != target {
		t.Fatalf("not stable: %+v -> %+v", m.l, again)
	}
}

// The limit is never above the firmware's, and comes back to it without a
// cap, whatever the order of caps, firmware resets and failed writes.
func TestTempLimitMachine(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		t.Repeat(rapid.StateMachineActions(&tempMachine{limit: 100, firmware: 100}))
	})
}
