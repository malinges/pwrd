// SPDX-License-Identifier: GPL-3.0-or-later

package statefile

import (
	"os"
	"testing"

	"github.com/malinges/pwrd/internal/core"
)

func TestExample(t *testing.T) {
	text, err := os.ReadFile("../../docs/examples/state.toml")
	if err != nil {
		t.Fatal(err)
	}
	m, err := Parse(text)
	if err != nil {
		t.Fatal(err)
	}
	if p, _ := m.Get(core.TierBattery); p != core.LowPower {
		t.Errorf("battery = %v", p)
	}
	if p, _ := m.Get(core.TierSlimTip); p != core.Performance {
		t.Errorf("slim-tip = %v", p)
	}
	if _, ok := m.Get(core.TierUSBC); ok {
		t.Error("usb-c remembered")
	}
	again, err := Parse(Format(m))
	if err != nil || again != m {
		t.Errorf("round trip: %v", err)
	}
}

func TestParseErrors(t *testing.T) {
	for name, text := range map[string]string{
		"no version":    "[remembered]\n",
		"bad version":   "version = 7\n",
		"unknown key":   "version = 1\nlast = \"balanced\"\n",
		"bad tier":      "version = 1\n[remembered]\nac = \"balanced\"\n",
		"bad profile":   "version = 1\n[remembered]\nbattery = \"turbo\"\n",
		"not allowed":   "version = 1\n[remembered]\nusb-c = \"performance\"\n",
		"usb-c-refused": "version = 1\n[remembered]\nusb-c-refused = \"balanced\"\n",
	} {
		if _, err := Parse([]byte(text)); err == nil {
			t.Errorf("%s: Parse succeeded", name)
		}
	}
}

func FuzzParse(f *testing.F) {
	f.Add([]byte("version = 1\n[remembered]\nbattery = \"low-power\"\n"))
	f.Fuzz(func(t *testing.T, b []byte) {
		m, err := Parse(b)
		if err != nil {
			return
		}
		if again, err := Parse(Format(m)); err != nil || again != m {
			t.Fatalf("accepted state does not round-trip: %v", err)
		}
	})
}
