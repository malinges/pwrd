// SPDX-License-Identifier: GPL-3.0-or-later

package core

import (
	"slices"
	"strings"
	"testing"
)

func ptr[T any](v T) *T { return &v }

func key(p ProfileScope, s SourceScope) TableKey { return TableKey{p, s} }

func TestChain(t *testing.T) {
	bal, cus := ForProfile(Balanced), ForProfile(Custom)
	tests := []struct {
		p    Profile
		s    Source
		want []TableKey
	}{
		// The design's worked example.
		{Balanced, USBCRefused, []TableKey{
			key(bal, OnUSBCRefused), key(DefaultProfile, OnUSBCRefused),
			key(bal, OnBattery), key(DefaultProfile, OnBattery),
			key(bal, DefaultSource), key(DefaultProfile, DefaultSource),
		}},
		{Balanced, Battery, []TableKey{
			key(bal, OnBattery), key(DefaultProfile, OnBattery),
			key(bal, DefaultSource), key(DefaultProfile, DefaultSource),
		}},
		{Balanced, USBC, []TableKey{
			key(bal, OnUSBC), key(DefaultProfile, OnUSBC),
			key(bal, OnCharger), key(DefaultProfile, OnCharger),
			key(bal, DefaultSource), key(DefaultProfile, DefaultSource),
		}},
		{Custom, SlimTip, []TableKey{
			key(cus, OnSlimTip), key(DefaultProfile, OnSlimTip),
			key(cus, OnCharger), key(DefaultProfile, OnCharger),
			key(cus, DefaultSource), key(DefaultProfile, DefaultSource),
		}},
		// Source-less: what battery_aware off reads.
		{Custom, 0, []TableKey{key(cus, DefaultSource), key(DefaultProfile, DefaultSource)}},
	}
	for _, tt := range tests {
		if got := chain(tt.p, tt.s); !slices.Equal(got, tt.want) {
			t.Errorf("chain(%s, %v) = %v, want %v", tt.p, tt.s, got, tt.want)
		}
	}
}

func TestTableKeyText(t *testing.T) {
	for k, want := range map[TableKey]string{
		key(DefaultProfile, DefaultSource):       "default",
		key(DefaultProfile, OnCharger):           "default.charger",
		key(ForProfile(Balanced), DefaultSource): "balanced",
		key(ForProfile(Balanced), OnUSBCRefused): "balanced.usb-c-refused",
	} {
		if got := k.String(); got != want {
			t.Errorf("%#v.String() = %q, want %q", k, got, want)
		}
	}
	for _, k := range TableKeys {
		got, err := ParseProfileScope(k.Profile.String())
		if err != nil || got != k.Profile {
			t.Errorf("ParseProfileScope(%q) = %v, %v", k.Profile, got, err)
		}
	}
	if len(TableKeys) != len(ProfileScopes)*(len(SourceScopes)+1) || TableKeys[0] != key(DefaultProfile, DefaultSource) {
		t.Errorf("TableKeys = %v", TableKeys)
	}
}

// The built-in tables alone match ppd's amd_pstate mapping.
func TestDefaultConfigMatchesPPD(t *testing.T) {
	lowPower := CPUSettings{Governor: Powersave, EPP: EPPPower, Boost: false, MinFreq: MinLowest}
	balanced := CPUSettings{Governor: Powersave, EPP: EPPBalancePerformance, Boost: true, MinFreq: MinLowestNonlinear}
	balancedBattery := balanced
	balancedBattery.EPP = EPPBalancePower
	perf := CPUSettings{Governor: GovernorPerformance, EPP: EPPPerformance, Boost: true, MinFreq: MinLowestNonlinear}
	want := map[Source]map[Profile]CPUSettings{
		Battery:     {LowPower: lowPower, Balanced: balancedBattery},
		USBCRefused: {LowPower: lowPower, Balanced: balancedBattery},
		USBC:        {LowPower: lowPower, Balanced: balanced},
		SlimTip:     {LowPower: lowPower, Balanced: balanced, Performance: perf, MaxPower: perf, Custom: perf},
	}
	c := DefaultConfig()
	for _, s := range Sources {
		if len(want[s]) != len(s.Available()) {
			t.Fatalf("%s: table covers %d profiles, firmware runs %d", s, len(want[s]), len(s.Available()))
		}
		for _, p := range s.Available() {
			if got := c.CPU(p, s); got != want[s][p] {
				t.Errorf("CPU(%s, %s) = %+v, want %+v", p, s, got, want[s][p])
			}
		}
	}
	for k := range c.Tables() {
		t.Errorf("DefaultConfig has user table %s", k)
	}
}

func TestPrecedence(t *testing.T) {
	bal := ForProfile(Balanced)
	user := key
	builtIn := func(p ProfileScope, s SourceScope) Origin { return Origin{Table: key(p, s), BuiltIn: true} }
	origin := func(p ProfileScope, s SourceScope) Origin { return Origin{Table: user(p, s)} }
	mf := func(khz uint32) MaxFreq { m, _ := MaxKHz(khz); return m }

	c, err := NewConfig(true, true, map[TableKey]CPUPatch{
		key(DefaultProfile, DefaultSource): {MaxFreq: ptr(mf(4_000_000))},
		key(DefaultProfile, OnBattery):     {Boost: ptr(false)},
		key(DefaultProfile, OnCharger):     {MinFreq: ptr(MinLowest)},
		key(bal, DefaultSource):            {MaxFreq: ptr(mf(4_500_000))},
		key(bal, OnBattery):                {EPP: ptr(EPPPower)},
	})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		p    Profile
		s    Source
		want Resolved
	}{
		{Balanced, USBCRefused, Resolved{
			CPU: CPUSettings{Powersave, EPPPower, false, MinLowestNonlinear, mf(4_500_000)},
			Origins: Origins{
				Governor: builtIn(bal, DefaultSource), EPP: origin(bal, OnBattery), Boost: origin(DefaultProfile, OnBattery),
				MinFreq: builtIn(DefaultProfile, DefaultSource), MaxFreq: origin(bal, DefaultSource),
			},
		}},
		// A user default.battery beats built-in low-power, even with the same value.
		{LowPower, Battery, Resolved{
			CPU: CPUSettings{Powersave, EPPPower, false, MinLowest, mf(4_000_000)},
			Origins: Origins{
				Governor: builtIn(ForProfile(LowPower), DefaultSource), EPP: builtIn(ForProfile(LowPower), DefaultSource),
				Boost: origin(DefaultProfile, OnBattery), MinFreq: builtIn(ForProfile(LowPower), DefaultSource),
				MaxFreq: origin(DefaultProfile, DefaultSource),
			},
		}},
		{Balanced, USBC, Resolved{
			CPU: CPUSettings{Powersave, EPPBalancePerformance, true, MinLowest, mf(4_500_000)},
			Origins: Origins{
				Governor: builtIn(bal, DefaultSource), EPP: builtIn(bal, DefaultSource), Boost: builtIn(DefaultProfile, DefaultSource),
				MinFreq: origin(DefaultProfile, OnCharger), MaxFreq: origin(bal, DefaultSource),
			},
		}},
		{Performance, SlimTip, Resolved{
			CPU: CPUSettings{GovernorPerformance, EPPPerformance, true, MinLowest, mf(4_000_000)},
			Origins: Origins{
				Governor: builtIn(DefaultProfile, DefaultSource), EPP: builtIn(DefaultProfile, DefaultSource),
				Boost: builtIn(DefaultProfile, DefaultSource), MinFreq: origin(DefaultProfile, OnCharger),
				MaxFreq: origin(DefaultProfile, DefaultSource),
			},
		}},
	}
	for _, tt := range tests {
		if got := c.Resolved(tt.p, tt.s); got != tt.want {
			t.Errorf("Resolved(%s, %s):\n got %+v\nwant %+v", tt.p, tt.s, got, tt.want)
		}
	}

	// With battery_aware off every source table is skipped, the built-in
	// balanced.battery included.
	c.BatteryAware = false
	want := CPUSettings{Powersave, EPPBalancePerformance, true, MinLowestNonlinear, mf(4_500_000)}
	for _, s := range Sources {
		if got := c.CPU(Balanced, s); got != want {
			t.Errorf("battery_aware off, balanced on %s = %+v, want %+v", s, got, want)
		}
	}
}

// Anything the user writes beats anything built in: a lone default table
// holds everywhere.
func TestLoneDefaultHoldsEverywhere(t *testing.T) {
	c, err := NewConfig(true, true, map[TableKey]CPUPatch{
		key(DefaultProfile, DefaultSource): {Governor: ptr(Powersave), EPP: ptr(EPPPower)},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range Sources {
		for _, p := range s.Available() {
			if got := c.CPU(p, s); got.Governor != Powersave || got.EPP != EPPPower {
				t.Errorf("%s on %s = %+v", p, s, got)
			}
		}
	}
}

func TestNewConfigRejects(t *testing.T) {
	tests := map[string]struct {
		tables map[TableKey]CPUPatch
		want   []string
	}{
		"unreachable usb-c": {
			map[TableKey]CPUPatch{key(ForProfile(Custom), OnUSBC): {}},
			[]string{"custom.usb-c: the firmware never runs custom on usb-c"},
		},
		"unreachable battery": {
			map[TableKey]CPUPatch{key(ForProfile(Performance), OnBattery): {Boost: ptr(false)}},
			[]string{"performance.battery: the firmware never runs"},
		},
		"unreachable refused": {
			map[TableKey]CPUPatch{key(ForProfile(MaxPower), OnUSBCRefused): {}},
			[]string{"max-power.usb-c-refused"},
		},
		"invalid key": {
			map[TableKey]CPUPatch{{Profile: 9}: {}},
			[]string{"invalid table"},
		},
		// One clashing default table breaks every performance-governor cell:
		// reported once, with each cell and both origins.
		"inherited clash": {
			map[TableKey]CPUPatch{key(DefaultProfile, DefaultSource): {EPP: ptr(EPPBalancePower)}},
			[]string{
				"performance with battery_aware off, performance on slim-tip, max-power with battery_aware off, max-power on slim-tip, custom with battery_aware off, custom on slim-tip: " +
					"the performance governor requires epp \"performance\" (governor from built-in default, epp from default)",
			},
		},
		"source table clash": {
			map[TableKey]CPUPatch{key(DefaultProfile, OnUSBCRefused): {Governor: ptr(GovernorPerformance)}},
			[]string{
				"low-power on usb-c-refused: the performance governor requires epp \"performance\" (governor from default.usb-c-refused, epp from built-in low-power)",
				"balanced on usb-c-refused: the performance governor requires epp \"performance\" (governor from default.usb-c-refused, epp from built-in balanced.battery)",
			},
		},
		// Valid on slim-tip, which the firmware runs, but invalid in the
		// source-less cell battery_aware off would read.
		"source-less cell": {
			map[TableKey]CPUPatch{
				key(ForProfile(Custom), DefaultSource): {EPP: ptr(EPPBalancePower)},
				key(ForProfile(Custom), OnSlimTip):     {EPP: ptr(EPPPerformance)},
			},
			[]string{"custom with battery_aware off: the performance governor"},
		},
	}
	for name, tt := range tests {
		_, err := NewConfig(true, true, tt.tables)
		if err == nil {
			t.Errorf("%s: NewConfig succeeded", name)
			continue
		}
		lines := strings.Split(err.Error(), "\n")
		if len(lines) != len(tt.want) {
			t.Errorf("%s: %d errors, want %d:\n%v", name, len(lines), len(tt.want), err)
			continue
		}
		for i, want := range tt.want {
			if !strings.HasPrefix(lines[i], want) {
				t.Errorf("%s: error %q, want prefix %q", name, lines[i], want)
			}
		}
	}
	if _, err := NewConfig(true, true, map[TableKey]CPUPatch{
		key(DefaultProfile, OnBattery):           {},
		key(DefaultProfile, OnUSBC):              {},
		key(ForProfile(MaxPower), OnCharger):     {},
		key(ForProfile(Balanced), OnUSBCRefused): {},
	}); err != nil {
		t.Errorf("reachable tables rejected: %v", err)
	}
}

func TestConfigDoesNotAlias(t *testing.T) {
	boost := false
	tables := map[TableKey]CPUPatch{key(DefaultProfile, DefaultSource): {Boost: &boost}}
	c, err := NewConfig(true, true, tables)
	if err != nil {
		t.Fatal(err)
	}
	boost = true
	tables[key(DefaultProfile, OnBattery)] = CPUPatch{}
	for k, patch := range c.Tables() {
		if k != key(DefaultProfile, DefaultSource) || *patch.Boost {
			t.Errorf("config changed with its input: %v %+v", k, patch)
		}
		*patch.Boost = true
	}
	if c.CPU(Custom, SlimTip).Boost {
		t.Error("config changed through Tables")
	}
}

func TestResolvedPanicsOffFirmware(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("no panic")
		}
	}()
	DefaultConfig().CPU(Performance, Battery)
}
