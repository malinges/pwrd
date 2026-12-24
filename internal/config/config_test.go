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
			fmt.Fprintf(&b, "%s %s %s: %s %s %t %s %s\n", name, p, s, x.Governor, x.EPP, x.Boost, x.MinFreq, x.MaxFreq)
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

// Files written before inheritance resolve as they did then. The golden file
// was captured with the old per-tier code.
func TestOldFormatGolden(t *testing.T) {
	var got strings.Builder
	for _, name := range []string{"v1-example", "v1-capped", "v1-tiers"} {
		text, err := os.ReadFile("testdata/" + name + ".toml")
		if err != nil {
			t.Fatal(err)
		}
		got.WriteString(cells(name, mustParse(t, text)))
	}
	want, err := os.ReadFile("testdata/resolved.golden")
	if err != nil {
		t.Fatal(err)
	}
	if got.String() != string(want) {
		t.Errorf("resolved cells differ from the golden file:\n got:\n%s\nwant:\n%s", got.String(), want)
	}
}

func TestExampleIsDefault(t *testing.T) {
	text, err := os.ReadFile("../../docs/examples/pwrd.toml")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := cells("", mustParse(t, text)), cells("", core.DefaultConfig()); got != want {
		t.Errorf("example resolves differently from DefaultConfig:\n got:\n%s\nwant:\n%s", got, want)
	}
}

func TestMinimal(t *testing.T) {
	if got := mustParse(t, []byte("version = 1\n")); !reflect.DeepEqual(got, core.DefaultConfig()) {
		t.Error("version-only config differs from defaults")
	}
}

func TestFormatCanonical(t *testing.T) {
	src := `version = 1
battery_aware = false
remember_profile = false
[profiles.balanced.usb-c]
epp = "balance_power"
max_freq = "max"
[profiles.custom.slim-tip]
boost = false
[profiles.default.charger]
min_freq = "lowest"
[profiles.balanced]
max_freq = 4500000
[profiles.default]
boost = true
[profiles.low-power.battery]
[profiles.performance]
`
	want := header + `
version = 1
battery_aware = false
remember_profile = false

[profiles.default]
boost = true

[profiles.default.charger]
min_freq = "lowest"

[profiles.balanced]
max_freq = 4500000

[profiles.balanced.usb-c]
epp = "balance_power"
max_freq = "max"

[profiles.custom.slim-tip]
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

	wantDefault := header + "\nversion = 1\nbattery_aware = true\nremember_profile = true\n"
	if got := string(Format(core.DefaultConfig())); got != wantDefault {
		t.Errorf("Format(DefaultConfig()):\n%s\nwant:\n%s", got, wantDefault)
	}
}

func TestPartialTablesInherit(t *testing.T) {
	c := mustParse(t, []byte(`version = 1
[profiles.default]
max_freq = 4000000
[profiles.default.battery]
boost = false
[profiles.balanced.usb-c-refused]
epp = "power"
`))
	bal := c.Resolved(core.Balanced, core.USBCRefused)
	if bal.CPU.EPP != core.EPPPower || bal.CPU.Boost || bal.CPU.MaxFreq.String() != "4000000" || bal.CPU.Governor != core.Powersave {
		t.Errorf("balanced on usb-c-refused = %+v", bal.CPU)
	}
	if got := bal.Origins.Boost.String(); got != "default.battery" {
		t.Errorf("boost from %s", got)
	}
	if got := c.CPU(core.Balanced, core.Battery).EPP; got != core.EPPBalancePower {
		t.Errorf("balanced on battery: epp %s, want the built-in balance_power", got)
	}
}

func TestParseErrors(t *testing.T) {
	tests := map[string]struct{ text, want string }{
		"no version":           {"battery_aware = true\n", "version: missing"},
		"future version":       {"version = 2\n", "only version 1"},
		"unknown key":          {"version = 1\nbatery_aware = true\n", "batery_aware"},
		"unknown profile":      {"version = 1\n[profiles.quiet]\nboost = true\n", "profiles.quiet: unknown platform profile"},
		"bad epp":              {"version = 1\n[profiles.low-power]\nepp = \"fast\"\n", "profiles.low-power: unknown epp"},
		"bad source epp":       {"version = 1\n[profiles.default.charger]\nepp = \"fast\"\n", "profiles.default.charger: unknown epp"},
		"bad max":              {"version = 1\n[profiles.low-power]\nmax_freq = \"4GHz\"\n", "max_freq"},
		"negative max":         {"version = 1\n[profiles.low-power]\nmax_freq = -1\n", "out of range"},
		"float max":            {"version = 1\n[profiles.low-power]\nmax_freq = 4.5\n", "integer"},
		"unreachable":          {"version = 1\n[profiles.performance.battery]\nboost = false\n", "performance.battery: the firmware never runs"},
		"unreachable refused":  {"version = 1\n[profiles.custom.usb-c-refused]\nboost = false\n", "never runs"},
		"governor epp":         {"version = 1\n[profiles.low-power]\ngovernor = \"performance\"\n", "low-power with battery_aware off, low-power on battery"},
		"inherited clash":      {"version = 1\n[profiles.default]\nepp = \"power\"\n", "(governor from built-in default, epp from default)"},
		"default source table": {"version = 1\n[profiles.balanced.default]\nboost = false\n", "profiles.balanced.default"},
		"unknown source":       {"version = 1\n[profiles.balanced.ac]\nboost = false\n", "ac"},
		"wrong type":           {"version = 1\nbattery_aware = \"yes\"\n", ""},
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
	text := "version = 1\n[profiles.default]\nmax_freq = 4000000\n[profiles.balanced.usb-c-refused]\nepp = \"power\"\n"
	got := string(FormatResolved(mustParse(t, []byte(text))))
	for _, want := range []string{
		`[balanced.usb-c-refused]
governor = "powersave"         # from built-in balanced
epp = "power"                  # from balanced.usb-c-refused
boost = true                   # from built-in default
min_freq = "lowest_nonlinear"  # from built-in default
max_freq = 4000000             # from default
`,
		"[custom.slim-tip]\ngovernor = \"performance\"       # from built-in default\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("FormatResolved lacks:\n%s\ngot:\n%s", want, got)
		}
	}
	// One block per cell the firmware runs: 2 profiles on 4 sources, and 3 on slim-tip only.
	if n := strings.Count(got, "\n["); n != 11 {
		t.Errorf("%d blocks, want 11", n)
	}

	off := string(FormatResolved(mustParse(t, []byte(strings.Replace(text, "version = 1\n", "version = 1\nbattery_aware = false\n", 1)))))
	if n := strings.Count(off, "\n["); n != len(core.Profiles) || !strings.Contains(off, "[balanced]\ngovernor") ||
		!strings.Contains(off, `epp = "balance_performance"    # from built-in balanced`) {
		t.Errorf("battery_aware off:\n%s", off)
	}
}

func genPatch(t *rapid.T) core.CPUPatch {
	var p core.CPUPatch
	if rapid.Bool().Draw(t, "setGov") {
		g := rapid.SampledFrom([]core.Governor{core.Powersave, core.GovernorPerformance}).Draw(t, "gov")
		p.Governor = &g
	}
	if rapid.Bool().Draw(t, "setEPP") {
		e := rapid.SampledFrom([]core.EPP{core.EPPDefault, core.EPPPerformance, core.EPPBalancePerformance, core.EPPBalancePower, core.EPPPower}).Draw(t, "epp")
		p.EPP = &e
	}
	if rapid.Bool().Draw(t, "setBoost") {
		b := rapid.Bool().Draw(t, "boost")
		p.Boost = &b
	}
	if rapid.Bool().Draw(t, "setMin") {
		m := rapid.SampledFrom([]core.MinFreq{core.MinLowest, core.MinLowestNonlinear}).Draw(t, "min")
		p.MinFreq = &m
	}
	if rapid.Bool().Draw(t, "setMax") {
		m := core.MaxHardware
		if khz := rapid.Uint32().Draw(t, "khz"); khz != 0 {
			m, _ = core.MaxKHz(khz)
		}
		p.MaxFreq = &m
	}
	return p
}

// Every valid config survives Format and Parse unchanged.
func TestFormatRoundTrip(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		keys := rapid.SliceOfNDistinct(rapid.SampledFrom(core.TableKeys), 0, 6, rapid.ID).Draw(t, "keys")
		tables := map[core.TableKey]core.CPUPatch{}
		for _, k := range keys {
			// Parse drops empty tables, which mean nothing.
			if p := genPatch(t); !p.IsEmpty() {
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
	for _, name := range []string{"../../docs/examples/pwrd.toml", "testdata/v1-capped.toml", "testdata/v1-tiers.toml"} {
		text, err := os.ReadFile(name)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(text)
	}
	f.Add([]byte("version = 1\n"))
	f.Add([]byte("version = 1\n[profiles.default]\nmax_freq = 4000000\n[profiles.default.charger]\nboost = true\n[profiles.balanced.usb-c-refused]\nepp = \"power\"\n"))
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
