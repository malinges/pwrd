// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/malinges/pwrd/internal/api"
	"github.com/malinges/pwrd/internal/bus/bustest"
	"github.com/malinges/pwrd/internal/mirror"
)

func put(t *testing.T, root, rel, v string) {
	t.Helper()
	p := filepath.Join(root, rel)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(v+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, root, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, rel))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

// fakeRoot is a machine on the slim-tip charger without ec_sys, so power
// detection falls back to power_supply.
func fakeRoot(t *testing.T) string {
	root := t.TempDir()
	put(t, root, "sys/firmware/acpi/platform_profile", "balanced")
	put(t, root, "sys/class/platform-profile/platform-profile-0/profile", "balanced")
	put(t, root, "sys/class/power_supply/ADP0/online", "1")
	put(t, root, "sys/class/power_supply/ucsi-source-psy-USBC000:001/online", "0")
	put(t, root, "sys/class/dmi/id/product_name", "83LT")
	put(t, root, "sys/devices/system/cpu/amd_pstate/status", "active")
	pol := "sys/devices/system/cpu/cpufreq/policy0/"
	for attr, v := range map[string]string{
		"scaling_governor": "performance", "energy_performance_preference": "performance", "boost": "1",
		"cpuinfo_min_freq": "427803", "amd_pstate_lowest_nonlinear_freq": "1480856", "cpuinfo_max_freq": "5462711",
		"scaling_min_freq": "1480856", "scaling_max_freq": "4500000",
	} {
		put(t, root, pol+attr, v)
	}
	return root
}

func TestDaemon(t *testing.T) {
	addr := bustest.Start(t)
	bustest.StartPolkit(t, addr)
	t.Setenv("DBUS_SYSTEM_BUS_ADDRESS", addr)
	root := fakeRoot(t)
	dir := t.TempDir()
	opts := options{root: root, config: filepath.Join(dir, "pwrd.toml"), state: filepath.Join(dir, "state.toml")}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, slog.New(slog.NewTextHandler(io.Discard, nil)), opts) }()

	client := bustest.Connect(t, addr)
	deadline := time.Now().Add(10 * time.Second)
	for {
		var has bool
		client.BusObject().Call("org.freedesktop.DBus.NameHasOwner", 0, mirror.LegacyName).Store(&has)
		if has {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("names not taken: %v", <-done)
		}
		time.Sleep(20 * time.Millisecond)
	}

	if got := read(t, root, "sys/devices/system/cpu/cpufreq/policy0/scaling_governor"); got != "powersave" {
		t.Errorf("balanced CPU settings not applied: governor %s", got)
	}
	obj := client.Object(api.Name, api.Path)
	v, err := obj.GetProperty(api.Iface + ".PowerSourceDetectionReason")
	if err != nil || v.Value() != "read-error" {
		t.Errorf("detection reason = %v, %v", v, err)
	}
	if err := obj.Call(api.Iface+".SetProfile", 0, "performance").Err; err != nil {
		t.Fatal(err)
	}
	if got := read(t, root, "sys/firmware/acpi/platform_profile"); got != "performance" {
		t.Errorf("profile file = %s", got)
	}
	ppd := client.Object(mirror.Name, mirror.Path)
	if v, err := ppd.GetProperty(mirror.Name + ".ActiveProfile"); err != nil || v.Value() != "performance" {
		t.Errorf("mirror ActiveProfile = %v, %v", v, err)
	}
	if got := read(t, root, "sys/devices/system/cpu/cpufreq/policy0/scaling_governor"); got != "performance" {
		t.Errorf("governor = %s", got)
	}
	if st, err := os.ReadFile(opts.state); err != nil || !strings.Contains(string(st), `slim-tip = "performance"`) {
		t.Errorf("state = %q, %v", st, err)
	}

	cancel()
	if err := <-done; err != nil {
		t.Errorf("run: %v", err)
	}
}

func TestSecondInstanceRefused(t *testing.T) {
	addr := bustest.Start(t)
	t.Setenv("DBUS_SYSTEM_BUS_ADDRESS", addr)
	holder := bustest.Connect(t, addr)
	if _, err := holder.RequestName(api.Name, dbus.NameFlagDoNotQueue); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	err := run(context.Background(), slog.New(slog.NewTextHandler(io.Discard, nil)),
		options{root: fakeRoot(t), config: filepath.Join(dir, "c"), state: filepath.Join(dir, "s")})
	if err == nil || !strings.Contains(err.Error(), "already owned") {
		t.Errorf("run = %v", err)
	}
}

func TestPPDRunningRefused(t *testing.T) {
	addr := bustest.Start(t)
	bustest.StartPolkit(t, addr)
	t.Setenv("DBUS_SYSTEM_BUS_ADDRESS", addr)
	holder := bustest.Connect(t, addr)
	if _, err := holder.RequestName(mirror.Name, dbus.NameFlagDoNotQueue); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	err := run(context.Background(), slog.New(slog.NewTextHandler(io.Discard, nil)),
		options{root: fakeRoot(t), config: filepath.Join(dir, "c"), state: filepath.Join(dir, "s")})
	if err == nil || !strings.Contains(err.Error(), "power-profiles-daemon") {
		t.Errorf("run = %v", err)
	}
}

func TestInvalidConfigStops(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "pwrd.toml")
	os.WriteFile(cfg, []byte("version = 1\nbogus = 1\n"), 0o644)
	err := run(context.Background(), slog.New(slog.NewTextHandler(io.Discard, nil)),
		options{root: fakeRoot(t), config: cfg, state: filepath.Join(dir, "s")})
	if err == nil || !strings.Contains(err.Error(), "bogus") {
		t.Errorf("run = %v", err)
	}
}

// recorder keeps the records it handles.
type recorder struct{ records *[]slog.Record }

func (r recorder) Enabled(context.Context, slog.Level) bool { return true }
func (r recorder) Handle(_ context.Context, rec slog.Record) error {
	*r.records = append(*r.records, rec)
	return nil
}
func (r recorder) WithAttrs([]slog.Attr) slog.Handler { return r }
func (r recorder) WithGroup(string) slog.Handler      { return r }

func TestTextInMessage(t *testing.T) {
	var records []slog.Record
	log := slog.New(textInMessage{recorder{&records}})
	log.Error("pwrd failed", "err", "/etc/pwrd/pwrd.toml: unknown keys:\nfoo", "n", 3)
	if len(records) != 1 {
		t.Fatal("no record")
	}
	want := `pwrd failed err="/etc/pwrd/pwrd.toml: unknown keys:\nfoo" n=3`
	if got := records[0].Message; got != want {
		t.Errorf("message = %q, want %q", got, want)
	}
	if records[0].NumAttrs() != 2 {
		t.Errorf("fields dropped: %d", records[0].NumAttrs())
	}
}
