// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/malinges/pwrd/internal/core"
)

func TestExampleIsDefault(t *testing.T) {
	text, err := os.ReadFile("../../docs/examples/pwrd.toml")
	if err != nil {
		t.Fatal(err)
	}
	got, err := Parse(text)
	if err != nil {
		t.Fatalf("Parse(example): %v", err)
	}
	if want := core.DefaultConfig(); !reflect.DeepEqual(got, want) {
		t.Errorf("example differs from DefaultConfig:\n got %+v\nwant %+v", got, want)
	}
}

func TestMinimal(t *testing.T) {
	got, err := Parse([]byte("version = 1\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, core.DefaultConfig()) {
		t.Error("version-only config differs from defaults")
	}
}

func TestFormatRoundTrip(t *testing.T) {
	src := `version = 1
battery_aware = false
remember_per_source = false
[profiles.balanced]
governor = "performance"
epp = "performance"
boost = true
min_freq = "lowest"
max_freq = 4500000
[profiles.balanced.usb-c]
governor = "powersave"
epp = "balance_power"
max_freq = "max"
[profiles.custom.slim-tip]
boost = false
[profiles.custom]
governor = "performance"
epp = "performance"
boost = true
min_freq = "lowest_nonlinear"
max_freq = "max"
`
	c, err := Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	again, err := Parse(Format(c))
	if err != nil {
		t.Fatalf("Parse(Format): %v\n%s", err, Format(c))
	}
	if !reflect.DeepEqual(c, again) {
		t.Errorf("round trip changed the config:\n%s", Format(c))
	}
	if c.BatteryAware || c.RememberPerSource {
		t.Error("booleans not read")
	}
	if got := c.CPU(core.Balanced, core.TierSlimTip).MaxFreq.String(); got != "4500000" {
		t.Errorf("max_freq = %s", got)
	}
	usbc, err := c.Profile(core.Balanced).ByTier[core.TierUSBC].Apply(c.Profile(core.Balanced).Base)
	if got := usbc; err != nil || got.Governor != core.Powersave || got.EPP != core.EPPBalancePower || got.MaxFreq != core.MaxHardware {
		t.Errorf("usb-c patch not applied: %+v", got)
	}
	if !reflect.DeepEqual(Parse2(t, Format(core.DefaultConfig())), core.DefaultConfig()) {
		t.Error("default round trip")
	}
}

func Parse2(t *testing.T, b []byte) core.Config {
	t.Helper()
	c, err := Parse(b)
	if err != nil {
		t.Fatalf("Parse: %v\n%s", err, b)
	}
	return c
}

func TestParseErrors(t *testing.T) {
	full := "governor = \"powersave\"\nepp = \"power\"\nboost = false\nmin_freq = \"lowest\"\nmax_freq = \"max\"\n"
	tests := map[string]struct{ text, want string }{
		"no version":       {"battery_aware = true\n", "version: missing"},
		"future version":   {"version = 2\n", "only version 1"},
		"unknown key":      {"version = 1\nbatery_aware = true\n", "batery_aware"},
		"unknown profile":  {"version = 1\n[profiles.quiet]\n" + full, "quiet"},
		"partial profile":  {"version = 1\n[profiles.low-power]\nepp = \"power\"\n", "all required"},
		"bad epp":          {"version = 1\n[profiles.low-power]\n" + strings.Replace(full, `"power"`, `"fast"`, 1), "unknown epp"},
		"bad max":          {"version = 1\n[profiles.low-power]\n" + strings.Replace(full, `"max"`, `"4GHz"`, 1), "max_freq"},
		"negative max":     {"version = 1\n[profiles.low-power]\n" + strings.Replace(full, `"max"`, `-1`, 1), "out of range"},
		"float max":        {"version = 1\n[profiles.low-power]\n" + strings.Replace(full, `"max"`, `4.5`, 1), "integer"},
		"unreachable tier": {"version = 1\n[profiles.performance]\n" + strings.Replace(full, `"powersave"`, `"performance"`, 1) + "[profiles.performance.battery]\nboost = false\n", "never runs"},
		"governor epp": {"version = 1\n[profiles.low-power]\n" + strings.Replace(full, `"powersave"`, `"performance"`, 1),
			"requires epp"},
		"unknown tier key": {"version = 1\n[profiles.balanced.ac]\nboost = false\n", "ac"},
		"wrong type":       {"version = 1\nbattery_aware = \"yes\"\n", ""},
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

func FuzzParse(f *testing.F) {
	ex, _ := os.ReadFile("../../docs/examples/pwrd.toml")
	f.Add(ex)
	f.Add([]byte("version = 1\n"))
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
