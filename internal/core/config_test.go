// SPDX-License-Identifier: GPL-3.0-or-later

package core

import (
	"slices"
	"strings"
	"testing"
)

func key(p ProfileScope, s SourceScope) TableKey { return TableKey{p, s} }

func TestChain(t *testing.T) {
	bal, cus := ForProfile(Balanced), ForProfile(Custom)
	tests := []struct {
		p    Profile
		s    Source
		want []TableKey
	}{
		{Balanced, Battery, []TableKey{
			key(bal, OnBattery), key(DefaultProfile, OnBattery),
			key(bal, DefaultSource), key(DefaultProfile, DefaultSource),
		}},
		// The design's worked example.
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

func TestCellTable(t *testing.T) {
	for _, tt := range []struct {
		p    Profile
		s    Source
		want string
	}{
		{Balanced, Battery, "balanced.battery"},
		{LowPower, USBC, "low-power.charger.usb-c"},
		{Custom, SlimTip, "custom.charger.slim-tip"},
	} {
		if got := CellTable(tt.p, tt.s).String(); got != tt.want {
			t.Errorf("CellTable(%s, %s) = %s, want %s", tt.p, tt.s, got, tt.want)
		}
	}
}

func TestTableKeyText(t *testing.T) {
	for k, want := range map[TableKey]string{
		key(DefaultProfile, DefaultSource):       "default",
		key(DefaultProfile, OnCharger):           "default.charger",
		key(ForProfile(Balanced), DefaultSource): "balanced",
		key(ForProfile(Balanced), OnUSBC):        "balanced.charger.usb-c",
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

// ppdTables is ppd's amd_pstate mapping with no frequency cap, as pwrd ships it.
func ppdTables() map[TableKey]CPUPatch {
	return map[TableKey]CPUPatch{
		key(DefaultProfile, DefaultSource): {
			Governor: new(GovernorPerformance), EPP: new(EPPPerformance), Boost: new(true),
			MinFreq: new(MinLowestNonlinear), MaxFreq: new(MaxHardware), MaxTemp: new(MaxTempFirmware),
		},
		key(ForProfile(LowPower), DefaultSource): {Governor: new(Powersave), EPP: new(EPPPower), Boost: new(false), MinFreq: new(MinLowest)},
		key(ForProfile(Balanced), DefaultSource): {Governor: new(Powersave), EPP: new(EPPBalancePerformance)},
		key(ForProfile(Balanced), OnBattery):     {EPP: new(EPPBalancePower)},
	}
}

func ppdConfig() Config {
	c, err := NewConfig(true, true, ppdTables())
	if err != nil {
		panic(err)
	}
	return c
}

func TestPPDConfig(t *testing.T) {
	lowPower := CPUSettings{Governor: Powersave, EPP: EPPPower, Boost: false, MinFreq: MinLowest}
	balanced := CPUSettings{Governor: Powersave, EPP: EPPBalancePerformance, Boost: true, MinFreq: MinLowestNonlinear}
	balancedBattery := balanced
	balancedBattery.EPP = EPPBalancePower
	perf := CPUSettings{Governor: GovernorPerformance, EPP: EPPPerformance, Boost: true, MinFreq: MinLowestNonlinear}
	want := map[Source]map[Profile]CPUSettings{
		Battery: {LowPower: lowPower, Balanced: balancedBattery},
		USBC:    {LowPower: lowPower, Balanced: balanced},
		SlimTip: {LowPower: lowPower, Balanced: balanced, Performance: perf, MaxPower: perf, Custom: perf},
	}
	c := ppdConfig()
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
}

func TestPrecedence(t *testing.T) {
	bal, low := ForProfile(Balanced), ForProfile(LowPower)
	cool := celsius(t, 65)
	mf := func(khz uint32) MaxFreq { m, _ := MaxKHz(khz); return m }
	tables := ppdTables()
	tables[key(DefaultProfile, DefaultSource)] = CPUPatch{
		Governor: new(GovernorPerformance), EPP: new(EPPPerformance), Boost: new(true),
		MinFreq: new(MinLowestNonlinear), MaxFreq: new(mf(4_000_000)), MaxTemp: new(MaxTempFirmware),
	}
	tables[key(DefaultProfile, OnBattery)] = CPUPatch{Boost: new(false), MaxTemp: new(cool)}
	tables[key(DefaultProfile, OnCharger)] = CPUPatch{MinFreq: new(MinLowest)}
	tables[key(bal, DefaultSource)] = CPUPatch{Governor: new(Powersave), EPP: new(EPPBalancePerformance), MaxFreq: new(mf(4_500_000))}
	tables[key(bal, OnUSBC)] = CPUPatch{EPP: new(EPPPower)}
	c, err := NewConfig(true, true, tables)
	if err != nil {
		t.Fatal(err)
	}
	def := key(DefaultProfile, DefaultSource)
	tests := []struct {
		p    Profile
		s    Source
		want Resolved
	}{
		// balanced.battery beats the default.battery level below it, and
		// default.battery beats the profile's own source-less table.
		{Balanced, Battery, Resolved{
			CPU: CPUSettings{Powersave, EPPBalancePower, false, MinLowestNonlinear, mf(4_500_000), cool},
			Origins: Origins{
				Governor: key(bal, DefaultSource), EPP: key(bal, OnBattery), Boost: key(DefaultProfile, OnBattery),
				MinFreq: def, MaxFreq: key(bal, DefaultSource), MaxTemp: key(DefaultProfile, OnBattery),
			},
		}},
		{LowPower, Battery, Resolved{
			CPU: CPUSettings{Powersave, EPPPower, false, MinLowest, mf(4_000_000), cool},
			Origins: Origins{
				Governor: key(low, DefaultSource), EPP: key(low, DefaultSource), Boost: key(DefaultProfile, OnBattery),
				MinFreq: key(low, DefaultSource), MaxFreq: def, MaxTemp: key(DefaultProfile, OnBattery),
			},
		}},
		{Balanced, USBC, Resolved{
			CPU: CPUSettings{Powersave, EPPPower, true, MinLowest, mf(4_500_000), MaxTempFirmware},
			Origins: Origins{
				Governor: key(bal, DefaultSource), EPP: key(bal, OnUSBC), Boost: def,
				MinFreq: key(DefaultProfile, OnCharger), MaxFreq: key(bal, DefaultSource), MaxTemp: def,
			},
		}},
		{Performance, SlimTip, Resolved{
			CPU:     CPUSettings{GovernorPerformance, EPPPerformance, true, MinLowest, mf(4_000_000), MaxTempFirmware},
			Origins: Origins{Governor: def, EPP: def, Boost: def, MinFreq: key(DefaultProfile, OnCharger), MaxFreq: def, MaxTemp: def},
		}},
	}
	for _, tt := range tests {
		if got := c.Resolved(tt.p, tt.s); got != tt.want {
			t.Errorf("Resolved(%s, %s):\n got %+v\nwant %+v", tt.p, tt.s, got, tt.want)
		}
	}

	// With battery_aware off every source table is skipped.
	c.BatteryAware = false
	want := CPUSettings{Powersave, EPPBalancePerformance, true, MinLowestNonlinear, mf(4_500_000), MaxTempFirmware}
	for _, s := range Sources {
		if got := c.CPU(Balanced, s); got != want {
			t.Errorf("battery_aware off, balanced on %s = %+v, want %+v", s, got, want)
		}
	}
}

// A complete default table alone is a config, and holds everywhere.
func TestDefaultAlone(t *testing.T) {
	want := CPUSettings{Powersave, EPPPower, true, MinLowest, MaxHardware, MaxTempFirmware}
	c, err := NewConfig(true, true, map[TableKey]CPUPatch{
		key(DefaultProfile, DefaultSource): {Governor: &want.Governor, EPP: &want.EPP, Boost: &want.Boost, MinFreq: &want.MinFreq, MaxFreq: &want.MaxFreq, MaxTemp: &want.MaxTemp},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range Sources {
		for _, p := range s.Available() {
			if got := c.CPU(p, s); got != want {
				t.Errorf("%s on %s = %+v", p, s, got)
			}
		}
	}
}

func TestNewConfigRejects(t *testing.T) {
	// Each case's tables are added to ppdTables, or replace them.
	tests := map[string]struct {
		tables  map[TableKey]CPUPatch
		replace bool
		want    []string
	}{
		"no default": {
			map[TableKey]CPUPatch{key(ForProfile(Balanced), DefaultSource): {Boost: new(true)}}, true,
			[]string{"default: governor, epp, boost, min_freq, max_freq, max_temp missing"},
		},
		"incomplete default": {
			map[TableKey]CPUPatch{key(DefaultProfile, DefaultSource): {Governor: new(Powersave), EPP: new(EPPPower), Boost: new(true)}}, false,
			[]string{"default: min_freq, max_freq, max_temp missing; the default table must set every setting"},
		},
		"unreachable usb-c": {
			map[TableKey]CPUPatch{key(ForProfile(Custom), OnUSBC): {}}, false,
			[]string{"custom.charger.usb-c: the firmware never runs custom on usb-c"},
		},
		"unreachable battery": {
			map[TableKey]CPUPatch{key(ForProfile(Performance), OnBattery): {Boost: new(false)}}, false,
			[]string{"performance.battery: the firmware never runs"},
		},
		"unreachable usb-c, empty": {
			map[TableKey]CPUPatch{key(ForProfile(MaxPower), OnUSBC): {}}, false,
			[]string{"max-power.charger.usb-c"},
		},
		"several, in order": {
			map[TableKey]CPUPatch{key(ForProfile(Custom), OnUSBC): {}, key(ForProfile(Performance), OnUSBC): {}, key(ForProfile(Performance), OnBattery): {}}, false,
			[]string{"performance.battery", "performance.charger.usb-c", "custom.charger.usb-c"},
		},
		"invalid key": {
			map[TableKey]CPUPatch{{Profile: 9}: {}}, false,
			[]string{"invalid table"},
		},
		// One clashing default table breaks every performance-governor cell:
		// reported once, with each cell and both origins.
		"inherited clash": {
			map[TableKey]CPUPatch{key(DefaultProfile, OnCharger): {EPP: new(EPPBalancePower)}}, false,
			[]string{
				"performance on slim-tip, max-power on slim-tip, custom on slim-tip: " +
					"the performance governor requires epp \"performance\" (governor from default, epp from default.charger)",
			},
		},
		"source table clash": {
			map[TableKey]CPUPatch{key(DefaultProfile, OnBattery): {Governor: new(GovernorPerformance)}}, false,
			[]string{
				"low-power on battery: the performance governor requires epp \"performance\" (governor from default.battery, epp from low-power)",
				"balanced on battery: the performance governor requires epp \"performance\" (governor from default.battery, epp from balanced.battery)",
			},
		},
		// Valid on slim-tip, which the firmware runs, but invalid in the
		// source-less cell battery_aware off would read.
		"source-less cell": {
			map[TableKey]CPUPatch{
				key(ForProfile(Custom), DefaultSource): {EPP: new(EPPBalancePower)},
				key(ForProfile(Custom), OnSlimTip):     {EPP: new(EPPPerformance)},
			}, false,
			[]string{"custom with battery_aware off: the performance governor"},
		},
	}
	for name, tt := range tests {
		tables := ppdTables()
		if tt.replace {
			tables = map[TableKey]CPUPatch{}
		}
		for k, patch := range tt.tables {
			tables[k] = patch
		}
		_, err := NewConfig(true, true, tables)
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
	reachable := ppdTables()
	for _, k := range []TableKey{
		key(DefaultProfile, OnBattery), key(DefaultProfile, OnUSBC),
		key(ForProfile(MaxPower), OnCharger), key(ForProfile(Balanced), OnUSBC),
	} {
		reachable[k] = CPUPatch{}
	}
	if _, err := NewConfig(true, true, reachable); err != nil {
		t.Errorf("reachable tables rejected: %v", err)
	}
}

func TestConfigDoesNotAlias(t *testing.T) {
	tables := ppdTables()
	def := tables[key(DefaultProfile, DefaultSource)]
	c, err := NewConfig(true, true, tables)
	if err != nil {
		t.Fatal(err)
	}
	*def.Boost = false
	tables[key(DefaultProfile, OnBattery)] = CPUPatch{}
	for k, patch := range c.Tables() {
		if k == key(DefaultProfile, OnBattery) || k == key(DefaultProfile, DefaultSource) && !*patch.Boost {
			t.Errorf("config changed with its input: %v %+v", k, patch)
		}
		if patch.Boost != nil {
			*patch.Boost = false
		}
	}
	if !c.CPU(Custom, SlimTip).Boost {
		t.Error("config changed through Tables")
	}
}

func TestResolvedPanicsOffFirmware(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("no panic")
		}
	}()
	ppdConfig().CPU(Performance, Battery)
}
