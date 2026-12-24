// SPDX-License-Identifier: GPL-3.0-or-later

package uevent

import (
	"context"
	"log/slog"
	"os"
	"testing"
)

func TestParseGolden(t *testing.T) {
	for _, tt := range []struct{ file, devpath, online string }{
		{"adp0-change.bin", "/devices/platform/ACPI0003:00/power_supply/ADP0", "1"},
		{"ucsi-online.bin", "/devices/platform/USBC000:00/power_supply/ucsi-source-psy-USBC000:001", "1"},
	} {
		msg, err := os.ReadFile("testdata/" + tt.file)
		if err != nil {
			t.Fatal(err)
		}
		ev, err := Parse(msg)
		if err != nil {
			t.Fatalf("%s: %v", tt.file, err)
		}
		if ev.Action != "change" || ev.Subsystem != "power_supply" || ev.DevPath != tt.devpath || ev.Env["POWER_SUPPLY_ONLINE"] != tt.online {
			t.Errorf("%s: %+v", tt.file, ev)
		}
	}
}

func TestParseRejects(t *testing.T) {
	udev, _ := os.ReadFile("testdata/libudev.bin")
	for name, msg := range map[string][]byte{
		"libudev":         udev,
		"empty":           nil,
		"no field value":  []byte("add@/x\x00ACTION=add\x00DEVPATH=/x\x00JUNK\x00"),
		"header mismatch": []byte("add@/x\x00ACTION=remove\x00DEVPATH=/x\x00"),
		"no devpath":      []byte("add@\x00ACTION=add\x00"),
	} {
		if _, err := Parse(msg); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func FuzzParse(f *testing.F) {
	for _, name := range []string{"adp0-change.bin", "ucsi-online.bin", "libudev.bin"} {
		b, _ := os.ReadFile("testdata/" + name)
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		ev, err := Parse(b)
		if err == nil && (ev.Action == "" || ev.DevPath == "") {
			t.Fatalf("accepted event without action or devpath: %+v", ev)
		}
	})
}

func TestSubscribeBindsAndStops(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	if err := Subscribe(ctx, slog.Default(), "power_supply", func() {}); err != nil {
		t.Skipf("no uevent socket here: %v", err)
	}
	cancel()
}
