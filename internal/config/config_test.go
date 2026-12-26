// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/malinges/pwrd/internal/core"
)

// cells renders every cell the firmware runs, as resolved with c's battery_aware.
func cells(name string, c core.Config) string {
	var b strings.Builder
	for _, s := range core.Sources {
		for _, p := range s.Available() {
			x := c.CPU(p, s)
			fmt.Fprintf(&b, "%s %s %s: %s %s %t %s %s %s\n", name, p, s, x.Governor, x.EPP, x.Boost, x.MinFreq, x.MaxFreq, x.MaxTemp)
		}
	}
	return b.String()
}

func mustParse(t *testing.T, text []byte) core.Config {
	t.Helper()
	c, err := Parse(text)
	if err != nil {
		t.Fatalf("Parse: %v\n%s", err, text)
	}
	return c
}

// head is the start of a minimal valid file: the top-level keys and a
// complete default table.
const head = `version = 1
battery_aware = true
remember_profile = true
[profiles.default]
governor = "powersave"
epp = "balance_performance"
boost = true
min_freq = "lowest_nonlinear"
max_freq = "max"
max_temp = "firmware"
`

// The shipped file matches ppd's amd_pstate mapping. The golden file was
// captured from pwrd's compiled-in defaults before they moved to the file.
func TestShippedConfig(t *testing.T) {
	text, err := os.ReadFile("../../dist/pwrd.toml")
	if err != nil {
		t.Fatal(err)
	}
	c := mustParse(t, text)
	want, err := os.ReadFile("testdata/shipped.golden")
	if err != nil {
		t.Fatal(err)
	}
	if got := cells("shipped", c); got != string(want) {
		t.Errorf("resolved cells differ from the golden file:\n got:\n%s\nwant:\n%s", got, want)
	}
	if !c.BatteryAware || !c.RememberProfile {
		t.Error("shipped flags are not ppd's")
	}
}

func TestFormatCanonical(t *testing.T) {
	src := `version = 1
battery_aware = false
remember_profile = false
[profiles.balanced.charger.usb-c]
epp = "balance_power"
max_freq = "max"
[profiles.custom.charger.slim-tip]
boost = false
[profiles.balanced.charger]
boost = false
max_temp = "firmware"
[profiles.default.charger]
min_freq = "lowest"
[profiles.balanced]
max_freq = 4500000
[profiles.default]
governor = "powersave"
epp = "power"
boost = true
min_freq = "lowest_nonlinear"
max_freq = 3000000
max_temp = 80
[profiles.low-power.battery]
[profiles.performance]
`
	want := header + `
version = 1
battery_aware = false
remember_profile = false

[profiles.default]
governor = "powersave"
epp = "power"
boost = true
min_freq = "lowest_nonlinear"
max_freq = 3000000
max_temp = 80

[profiles.default.charger]
min_freq = "lowest"

[profiles.balanced]
max_freq = 4500000

[profiles.balanced.charger]
boost = false
max_temp = "firmware"

[profiles.balanced.charger.usb-c]
epp = "balance_power"
max_freq = "max"

[profiles.custom.charger.slim-tip]
boost = false
`
	c := mustParse(t, []byte(src))
	if got := string(Format(c)); got != want {
		t.Errorf("Format:\n%s\nwant:\n%s", got, want)
	}
	if !reflect.DeepEqual(mustParse(t, Format(c)), c) {
		t.Error("round trip changed the config")
	}
	if got := c.CPU(core.Balanced, core.Battery).MaxFreq.String(); got != "4500000" {
		t.Errorf("max_freq = %s", got)
	}
}

func TestPartialTablesInherit(t *testing.T) {
	c := mustParse(t, []byte(head+`[profiles.default.battery]
boost = false
[profiles.balanced.battery]
epp = "power"
[profiles.balanced]
max_freq = 4000000
`))
	bal := c.Resolved(core.Balanced, core.Battery)
	if bal.CPU.EPP != core.EPPPower || bal.CPU.Boost || bal.CPU.MaxFreq.String() != "4000000" || bal.CPU.Governor != core.Powersave {
		t.Errorf("balanced on battery = %+v", bal.CPU)
	}
	if got := bal.Origins.Boost.String(); got != "default.battery" {
		t.Errorf("boost from %s", got)
	}
	if got := c.CPU(core.LowPower, core.USBC); got.MaxFreq != core.MaxHardware || !got.Boost {
		t.Errorf("low-power on usb-c = %+v, want the default table's", got)
	}
}

func TestParseErrors(t *testing.T) {
	flags := "version = 1\nbattery_aware = true\nremember_profile = true\n"
	tests := map[string]struct{ text, want string }{
		"no version":                {"battery_aware = true\n", "version: missing"},
		"future version":            {"version = 2\n", "only version 1"},
		"future version, new key":   {"version = 2\nnew = 1\n", "only version 1"},
		"no battery_aware":          {"version = 1\nremember_profile = true\n", "battery_aware: missing"},
		"no remember_profile":       {"version = 1\nbattery_aware = true\n", "remember_profile: missing"},
		"no default":                {flags, "default: governor, epp, boost, min_freq, max_freq, max_temp missing"},
		"incomplete default":        {flags + "[profiles.default]\nboost = true\n", "default: governor, epp, min_freq, max_freq, max_temp missing"},
		"unknown key":               {head + "batery_aware = true\n", "batery_aware"},
		"unknown profile":           {head + "[profiles.quiet]\nboost = true\n", "profiles.quiet: unknown platform profile"},
		"bad epp":                   {head + "[profiles.low-power]\nepp = \"fast\"\n", "profiles.low-power: unknown epp"},
		"bad source epp":            {head + "[profiles.default.charger]\nepp = \"fast\"\n", "profiles.default.charger: unknown epp"},
		"bad max":                   {head + "[profiles.low-power]\nmax_freq = \"4GHz\"\n", "max_freq"},
		"negative max":              {head + "[profiles.low-power]\nmax_freq = -1\n", "out of range"},
		"float max":                 {head + "[profiles.low-power]\nmax_freq = 4.5\n", "integer"},
		"bad temp":                  {head + "[profiles.low-power]\nmax_temp = \"max\"\n", `max_temp "max": want "firmware" or an integer in °C`},
		"temp typo":                 {head + "[profiles.low-power]\nmax_temp = 6\n", "at least 50"},
		"negative temp":             {head + "[profiles.low-power]\nmax_temp = -65\n", "out of range"},
		"float temp":                {head + "[profiles.low-power]\nmax_temp = 65.5\n", "integer"},
		"unreachable":               {head + "[profiles.performance.battery]\nboost = false\n", "performance.battery: the firmware never runs"},
		"refused source table":      {head + "[profiles.balanced.usb-c-refused]\nboost = false\n", "usb-c-refused"},
		"flat usb-c table":          {head + "[profiles.balanced.usb-c]\nboost = false\n", "profiles.balanced.usb-c"},
		"unreachable charger.usb-c": {head + "[profiles.custom.charger.usb-c]\nboost = false\n", "custom.charger.usb-c: the firmware never runs custom on usb-c"},
		"charger slim-tip at top":   {head + "[profiles.balanced.slim-tip]\nboost = false\n", "profiles.balanced.slim-tip"},
		"governor epp":              {head + "[profiles.low-power]\ngovernor = \"performance\"\n", "low-power with battery_aware off, low-power on battery"},
		"inherited clash":           {head + "[profiles.custom]\ngovernor = \"performance\"\n", "custom with battery_aware off, custom on slim-tip: the performance governor requires epp \"performance\" (governor from custom, epp from default)"},
		"default source table":      {head + "[profiles.balanced.default]\nboost = false\n", "profiles.balanced.default"},
		"unknown source":            {head + "[profiles.balanced.ac]\nboost = false\n", "ac"},
		"wrong type":                {"version = 1\nbattery_aware = \"yes\"\n", ""},
	}
	for name, tt := range tests {
		_, err := Parse([]byte(tt.text))
		if err == nil {
			t.Errorf("%s: Parse succeeded", name)
			continue
		}
		if !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: error %q does not mention %q", name, err, tt.want)
		}
	}
}

func TestFormatResolved(t *testing.T) {
	text := head + "[profiles.default.charger]\nmax_freq = 4000000\n[profiles.balanced.battery]\nepp = \"power\"\nmax_temp = 65\n[profiles.custom]\ngovernor = \"performance\"\nepp = \"performance\"\n"
	got := string(FormatResolved(mustParse(t, []byte(text))))
	for _, want := range []string{
		`[balanced.battery]
governor = "powersave"         # from default
epp = "power"                  # from balanced.battery
boost = true                   # from default
min_freq = "lowest_nonlinear"  # from default
max_freq = "max"               # from default
max_temp = 65                  # from balanced.battery
`,
		"[custom.charger.slim-tip]\ngovernor = \"performance\"       # from custom\n",
		"[low-power.charger.usb-c]\ngovernor = \"powersave\"         # from default\nepp = \"balance_performance\"    # from default\nboost = true                   # from default\nmin_freq = \"lowest_nonlinear\"  # from default\nmax_freq = 4000000             # from default.charger\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("FormatResolved lacks:\n%s\ngot:\n%s", want, got)
		}
	}
	// One block per cell the firmware runs: 2 profiles on 3 sources, and 3 on slim-tip only.
	if n := strings.Count(got, "\n["); n != 9 {
		t.Errorf("%d blocks, want 9", n)
	}

	off := string(FormatResolved(mustParse(t, []byte(strings.Replace(text, "battery_aware = true", "battery_aware = false", 1)))))
	if n := strings.Count(off, "\n["); n != len(core.Profiles) || !strings.Contains(off, "[balanced]\ngovernor") ||
		!strings.Contains(off, `max_freq = "max"               # from default`) || strings.Contains(off, "charger") {
		t.Errorf("battery_aware off:\n%s", off)
	}
}

var (
	genGovernor = rapid.SampledFrom([]core.Governor{core.Powersave, core.GovernorPerformance})
	genEPP      = rapid.SampledFrom([]core.EPP{core.EPPPerformance, core.EPPBalancePerformance, core.EPPBalancePower, core.EPPPower})
	genMinFreq  = rapid.SampledFrom([]core.MinFreq{core.MinLowest, core.MinLowestNonlinear})
	genMaxFreq  = rapid.Custom(func(t *rapid.T) core.MaxFreq {
		if khz := rapid.Uint32().Draw(t, "khz"); khz != 0 {
			m, _ := core.MaxKHz(khz)
			return m
		}
		return core.MaxHardware
	})
	genMaxTemp = rapid.Custom(func(t *rapid.T) core.MaxTemp {
		m, _ := core.MaxCelsius(rapid.Uint32().Draw(t, "celsius")) // too low: the firmware's
		return m
	})
)

// genPatch draws a patch; complete patches set every setting, as the
// default table must.
func genPatch(t *rapid.T, complete bool) core.CPUPatch {
	set := func(name string) bool { return complete || rapid.Bool().Draw(t, name) }
	var p core.CPUPatch
	if set("setGov") {
		p.Governor = new(genGovernor.Draw(t, "gov"))
	}
	if set("setEPP") {
		p.EPP = new(genEPP.Draw(t, "epp"))
	}
	if set("setBoost") {
		p.Boost = new(rapid.Bool().Draw(t, "boost"))
	}
	if set("setMin") {
		p.MinFreq = new(genMinFreq.Draw(t, "min"))
	}
	if set("setMax") {
		p.MaxFreq = new(genMaxFreq.Draw(t, "max"))
	}
	if set("setTemp") {
		p.MaxTemp = new(genMaxTemp.Draw(t, "temp"))
	}
	return p
}

// Every valid config survives Format and Parse unchanged.
func TestFormatRoundTrip(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		keys := rapid.SliceOfNDistinct(rapid.SampledFrom(core.TableKeys[1:]), 0, 6, rapid.ID).Draw(t, "keys")
		tables := map[core.TableKey]core.CPUPatch{{}: genPatch(t, true)}
		for _, k := range keys {
			// Parse drops empty tables, which mean nothing.
			if p := genPatch(t, false); !p.IsEmpty() {
				tables[k] = p
			}
		}
		c, err := core.NewConfig(rapid.Bool().Draw(t, "batteryAware"), rapid.Bool().Draw(t, "remember"), tables)
		if err != nil {
			t.Skip("invalid tables")
		}
		again, err := Parse(Format(c))
		if err != nil || !reflect.DeepEqual(c, again) {
			t.Fatalf("round trip: %v\n%s", err, Format(c))
		}
	})
}

func FuzzParse(f *testing.F) {
	shipped, err := os.ReadFile("../../dist/pwrd.toml")
	if err != nil {
		f.Fatal(err)
	}
	f.Add(shipped)
	f.Add([]byte(head))
	f.Add([]byte(head + "[profiles.default.charger]\nboost = false\n[profiles.balanced.battery]\nepp = \"power\"\n"))
	f.Fuzz(func(t *testing.T, b []byte) {
		c, err := Parse(b)
		if err != nil {
			return
		}
		again, err := Parse(Format(c))
		if err != nil || !reflect.DeepEqual(c, again) {
			t.Fatalf("accepted config does not round-trip: %v\n%s", err, Format(c))
		}
	})
}
