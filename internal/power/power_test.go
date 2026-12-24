// SPDX-License-Identifier: GPL-3.0-or-later

package power

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/malinges/pwrd/internal/core"
	"github.com/malinges/pwrd/internal/engine"
)

const fakeDSDT = "not a real DSDT"

func put(t *testing.T, root, rel string, data []byte) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// newRoot builds a root for the decoded model with the given EC image and
// power_supply state (mains online, ucsi ports online).
func newRoot(t *testing.T, ecImage string, mains string, ucsi ...string) (*Source, string) {
	root := t.TempDir()
	put(t, root, dmiProduct, []byte("83LT\n"))
	put(t, root, dsdt, []byte(fakeDSDT))
	put(t, root, lockdown, []byte("[none] integrity confidentiality\n"))
	put(t, root, "sys/kernel/debug/other/x", nil)
	if ecImage != "" {
		b, err := os.ReadFile("testdata/ec/" + ecImage + ".bin")
		if err != nil {
			t.Fatal(err)
		}
		put(t, root, ecIO, b)
	}
	put(t, root, mainsOnline, []byte(mains+"\n"))
	for i, on := range ucsi {
		put(t, root, "sys/class/power_supply/ucsi-source-psy-USBC000:00"+string(rune('1'+i))+"/online", []byte(on+"\n"))
	}
	sum := sha256.Sum256([]byte(fakeDSDT))
	return &Source{Root: root, model: model{product: "83LT", dsdt: hex.EncodeToString(sum[:])}}, root
}

// No USB-C port is online here: TestECRefusedByPort covers refusals.
func TestECFixtures(t *testing.T) {
	for _, tt := range []struct {
		image string
		src   core.Source
		watts uint32
		gpu   uint8
	}{
		{"battery", core.Battery, 0, 0},
		{"usbc-100w", core.USBC, 100, 2},
		{"usbc-94w", core.USBC, 94, 3},
		{"usbc-60w-refused", core.Battery, 0, 0},
		{"slim-tip", core.SlimTip, 245, 0},
		{"usbc-and-slim-tip", core.SlimTip, 245, 0},
	} {
		s, _ := newRoot(t, tt.image, "1")
		r, err := s.Read()
		if err != nil {
			t.Fatalf("%s: %v", tt.image, err)
		}
		want := engine.PowerReading{Source: tt.src, Detection: engine.DetectEC, AdapterWatts: tt.watts, GPULevel: tt.gpu}
		if r != want {
			t.Errorf("%s: %+v, want %+v", tt.image, r, want)
		}
	}
}

// A refused charger is a USB-C port online on battery. The EC's APTS isn't
// used: it lags the port's uevent and stays 3 after unplugging, which the
// usbc-60w-refused image shows with every port offline. On a charger, an
// online port means nothing: the slim tip has priority over a working USB-C
// charger, which is no refusal.
func TestECRefusedByPort(t *testing.T) {
	for _, tt := range []struct {
		image   string
		port    string
		src     core.Source
		refused bool
	}{
		{"battery", "1", core.Battery, true},
		{"battery", "0", core.Battery, false},
		{"usbc-60w-refused", "1", core.Battery, true},
		{"usbc-60w-refused", "0", core.Battery, false},
		{"usbc-100w", "1", core.USBC, false},
		{"usbc-and-slim-tip", "1", core.SlimTip, false},
	} {
		s, _ := newRoot(t, tt.image, "0", "0", tt.port, "0")
		r, err := s.Read()
		if err != nil {
			t.Fatalf("%s: %v", tt.image, err)
		}
		if r.Source != tt.src || r.ChargerRefused != tt.refused || r.Detection != engine.DetectEC {
			t.Errorf("%s, port online %s: %+v", tt.image, tt.port, r)
		}
	}
}

func TestFallback(t *testing.T) {
	for _, tt := range []struct {
		name    string
		mains   string
		ucsi    []string
		want    core.Source
		refused bool
	}{
		{"battery", "0", []string{"0", "0", "0"}, core.Battery, false},
		{"refused USB-C", "0", []string{"0", "1", "0"}, core.Battery, true},
		{"USB-C", "1", []string{"1", "0", "0"}, core.USBC, false},
		{"slim tip", "1", []string{"0", "0", "0"}, core.SlimTip, false},
		{"no ucsi ports", "1", nil, core.SlimTip, false},
	} {
		s, _ := newRoot(t, "", tt.mains, tt.ucsi...)
		r, err := s.Read()
		if err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		if r.Source != tt.want || r.ChargerRefused != tt.refused || r.Detection != engine.DetectFallback || r.Reason != engine.ReasonModuleNotLoaded {
			t.Errorf("%s: %+v", tt.name, r)
		}
	}
}

func TestFallbackReasons(t *testing.T) {
	t.Run("dmi-mismatch", func(t *testing.T) {
		s, root := newRoot(t, "slim-tip", "1")
		put(t, root, dmiProduct, []byte("21KC\n"))
		if r, _ := s.Read(); r.Reason != engine.ReasonDMIMismatch || r.Detection != engine.DetectFallback {
			t.Errorf("%+v", r)
		}
	})
	t.Run("no DMI", func(t *testing.T) {
		s, root := newRoot(t, "slim-tip", "1")
		os.Remove(filepath.Join(root, dmiProduct))
		if r, _ := s.Read(); r.Reason != engine.ReasonDMIMismatch {
			t.Errorf("%+v", r)
		}
	})
	// An unreadable model name isn't a different model: it is reported as
	// a read error, which pwrctl notify reports, and retried.
	t.Run("unreadable DMI", func(t *testing.T) {
		s, root := newRoot(t, "slim-tip", "1")
		os.Remove(filepath.Join(root, dmiProduct))
		if err := os.Mkdir(filepath.Join(root, dmiProduct), 0o755); err != nil {
			t.Fatal(err)
		}
		if r, _ := s.Read(); r.Reason != engine.ReasonReadError {
			t.Errorf("%+v", r)
		}
		os.Remove(filepath.Join(root, dmiProduct))
		put(t, root, dmiProduct, []byte("83LT\n"))
		if r, _ := s.Read(); r.Reason != engine.ReasonOK || r.Detection != engine.DetectEC {
			t.Errorf("not retried once readable: %+v", r)
		}
	})
	t.Run("dsdt-changed", func(t *testing.T) {
		s, root := newRoot(t, "slim-tip", "1")
		put(t, root, dsdt, []byte("updated BIOS"))
		if r, _ := s.Read(); r.Reason != engine.ReasonDSDTChanged {
			t.Errorf("%+v", r)
		}
	})
	t.Run("debugfs-unavailable", func(t *testing.T) {
		s, root := newRoot(t, "", "1")
		os.RemoveAll(filepath.Join(root, debugfs))
		if r, _ := s.Read(); r.Reason != engine.ReasonDebugfsUnavailable {
			t.Errorf("%+v", r)
		}
	})
	t.Run("short read", func(t *testing.T) {
		s, root := newRoot(t, "", "1")
		put(t, root, ecIO, make([]byte, 0x60))
		if r, _ := s.Read(); r.Reason != engine.ReasonReadError {
			t.Errorf("%+v", r)
		}
	})
	t.Run("lockdown", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root ignores file modes")
		}
		s, root := newRoot(t, "slim-tip", "1")
		put(t, root, lockdown, []byte("none [integrity] confidentiality\n"))
		os.Chmod(filepath.Join(root, ecIO), 0)
		if r, _ := s.Read(); r.Reason != engine.ReasonLockdown {
			t.Errorf("%+v", r)
		}
	})
	t.Run("recovers", func(t *testing.T) {
		s, root := newRoot(t, "", "1")
		if r, _ := s.Read(); r.Detection != engine.DetectFallback {
			t.Fatalf("%+v", r)
		}
		b, _ := os.ReadFile("testdata/ec/usbc-100w.bin")
		put(t, root, ecIO, b) // ec_sys loaded later
		if r, _ := s.Read(); r.Detection != engine.DetectEC || r.Source != core.USBC {
			t.Errorf("%+v", r)
		}
	})
}

func TestFallbackErrors(t *testing.T) {
	s, root := newRoot(t, "", "1", "x")
	if _, err := s.Read(); err == nil {
		t.Error("bad ucsi value accepted")
	}
	os.Remove(filepath.Join(root, mainsOnline))
	if _, err := s.Read(); err == nil {
		t.Error("missing ADP0 accepted")
	}
}

func FuzzDecodeEC(f *testing.F) {
	f.Add(byte(100), byte(0x90), byte(2))
	f.Fuzz(func(t *testing.T, watts, adapt, dgdf byte) {
		r := decodeEC(watts, adapt, dgdf)
		if r.Source == 0 {
			t.Fatal("no source")
		}
		if (r.Source == core.SlimTip) != (adapt&0x88 == 0x88) {
			t.Fatalf("slim tip must be exactly ADPT and ACMO: %#x -> %s", adapt, r.Source)
		}
	})
}

func TestUnreadableDSDTIsReadError(t *testing.T) {
	s, root := newRoot(t, "slim-tip", "1")
	os.Remove(filepath.Join(root, dsdt))
	if r, _ := s.Read(); r.Reason != engine.ReasonReadError {
		t.Errorf("%+v", r)
	}
	// Not cached: once readable, the EC is used.
	put(t, root, dsdt, []byte(fakeDSDT))
	if r, _ := s.Read(); r.Detection != engine.DetectEC {
		t.Errorf("after it became readable: %+v", r)
	}
}
