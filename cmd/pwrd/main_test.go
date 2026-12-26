// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/malinges/pwrd/internal/api"
	"github.com/malinges/pwrd/internal/bus/bustest"
	"github.com/malinges/pwrd/internal/config"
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

// installShipped writes the config the package installs to path.
func installShipped(t *testing.T, path string) []byte {
	t.Helper()
	text, err := os.ReadFile("../../dist/pwrd.toml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, text, 0o644); err != nil {
		t.Fatal(err)
	}
	return text
}

func TestDaemon(t *testing.T) {
	addr := bustest.Start(t)
	bustest.StartPolkit(t, addr)
	t.Setenv("DBUS_SYSTEM_BUS_ADDRESS", addr)
	root := fakeRoot(t)
	dir := t.TempDir()
	opts := options{root: root, config: filepath.Join(dir, "pwrd.toml"), state: filepath.Join(dir, "state.toml")}
	shipped := installShipped(t, opts.config)
	// A corrupt state file doesn't stop pwrd; the next save replaces it.
	if err := os.WriteFile(opts.state, []byte("corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}
	var log strings.Builder // read once run has returned

	// A client that reacts to pwrd's name appearing must find its objects.
	client := bustest.Connect(t, addr)
	if err := client.AddMatchSignal(dbus.WithMatchMember("NameOwnerChanged"), dbus.WithMatchArg(0, api.Name)); err != nil {
		t.Fatal(err)
	}
	appeared := make(chan *dbus.Signal, 4)
	client.Signal(appeared)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, slog.New(slog.NewTextHandler(&log, nil)), opts) }()

	select {
	case <-appeared:
		if _, err := client.Object(api.Name, api.Path).GetProperty(api.Iface + ".PowerSource"); err != nil {
			t.Errorf("property read as the name appears: %v", err)
		}
	case <-time.After(10 * time.Second):
		cancel()
		t.Fatalf("%s not taken: %v", api.Name, <-done)
	}
	client.RemoveSignal(appeared)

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
	if got := read(t, root, "sys/devices/system/cpu/cpufreq/policy0/scaling_max_freq"); got != "5462711" {
		t.Errorf("balanced max = %s, want the hardware maximum", got)
	}
	obj := client.Object(api.Name, api.Path)
	v, err := obj.GetProperty(api.Iface + ".PowerSourceDetectionReason")
	if err != nil || v.Value() != "read-error" {
		t.Errorf("detection reason = %v, %v", v, err)
	}
	if err := obj.Call(api.Iface+".SetProfile", 0, "performance").Err; err != nil {
		t.Fatal(err)
	}
	if got := read(t, root, "sys/class/platform-profile/platform-profile-0/profile"); got != "performance" {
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
	// The legacy /sys/firmware/acpi/platform_profile refuses custom; the
	// handler's class file takes it.
	if err := obj.Call(api.Iface+".SetProfile", 0, "custom").Err; err != nil {
		t.Fatal(err)
	}
	if got := read(t, root, "sys/class/platform-profile/platform-profile-0/profile"); got != "custom" {
		t.Errorf("profile file = %s, want custom", got)
	}

	// On resume pwrd reads everything again, without waiting for the resync.
	if _, err := client.RequestName("org.freedesktop.login1", dbus.NameFlagDoNotQueue); err != nil {
		t.Fatal(err)
	}
	const governor = "sys/devices/system/cpu/cpufreq/policy0/scaling_governor"
	if err := os.WriteFile(filepath.Join(root, governor), []byte("powersave\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := client.Emit("/org/freedesktop/login1", "org.freedesktop.login1.Manager.PrepareForSleep", false); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); read(t, root, governor) != "performance"; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("drift not corrected on resume")
		}
	}

	cancel()
	if err := <-done; err != nil {
		t.Errorf("run: %v", err)
	}
	if !strings.Contains(log.String(), "state file unreadable") {
		t.Errorf("corrupt state file not logged:\n%s", &log)
	}
	if text, err := os.ReadFile(opts.config); err != nil || string(text) != string(shipped) {
		t.Errorf("config file changed: %v\n%s", err, text)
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
	installShipped(t, filepath.Join(dir, "c"))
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
	installShipped(t, filepath.Join(dir, "c"))
	err := run(context.Background(), slog.New(slog.NewTextHandler(io.Discard, nil)),
		options{root: fakeRoot(t), config: filepath.Join(dir, "c"), state: filepath.Join(dir, "s")})
	if err == nil || !strings.Contains(err.Error(), "power-profiles-daemon") {
		t.Errorf("run = %v", err)
	}
	if got := exitCode(err); got != 1 {
		t.Errorf("exit code %d, want 1: a restart may help", got)
	}
}

func TestInvalidConfigStops(t *testing.T) {
	shipped, err := os.ReadFile("../../dist/pwrd.toml")
	if err != nil {
		t.Fatal(err)
	}
	tests := map[string]struct {
		text *string // nil: no file
		want string
	}{
		"no file":     {nil, "pwrd.toml: no such file or directory"},
		"unknown key": {new("version = 1\nbogus = 1\n"), "bogus"},
		// A charger epp clashing with the default performance governor
		// names the cells it breaks and where each setting comes from.
		"inherited clash": {new(string(shipped) + "[profiles.default.charger]\nepp = \"power\"\n"),
			"performance on slim-tip, max-power on slim-tip, custom on slim-tip: the performance governor requires epp \"performance\" (governor from default, epp from default.charger)"},
	}
	for name, tt := range tests {
		dir := t.TempDir()
		cfg := filepath.Join(dir, "pwrd.toml")
		if tt.text != nil {
			if err := os.WriteFile(cfg, []byte(*tt.text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		err := run(context.Background(), slog.New(slog.NewTextHandler(io.Discard, nil)),
			options{root: fakeRoot(t), config: cfg, state: filepath.Join(dir, "s")})
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: run = %v", name, err)
		}
		if got := exitCode(err); got != config.ExitInvalid {
			t.Errorf("%s: exit code %d, want %d", name, got, config.ExitInvalid)
		}
	}
}

// The unit doesn't restart pwrd on the status it exits with on a bad config.
func TestUnitKnowsExitInvalid(t *testing.T) {
	unit, err := os.ReadFile("../../dist/pwrd.service")
	if err != nil {
		t.Fatal(err)
	}
	want := "\nRestartPreventExitStatus=" + strconv.Itoa(config.ExitInvalid) + "\n"
	if !strings.Contains(string(unit), want) {
		t.Errorf("dist/pwrd.service lacks %q", strings.TrimSpace(want))
	}
}
