// SPDX-License-Identifier: GPL-3.0-or-later

package mirror

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/malinges/pwrd/internal/bus/bustest"
	"github.com/malinges/pwrd/internal/core"
)

const ppdBinary = "/usr/lib/power-profiles-daemon"

// startPPD runs the real ppd on a private bus, with its sysfs redirected to
// a temporary directory through UMOCKDEV_DIR, its CPU drivers and actions
// blocked, and logind off: it touches nothing outside the test. UPower stays
// enabled (it isn't on the private bus) because disabling it turns
// BatteryAware off.
func startPPD(t *testing.T) *env {
	if _, err := os.Stat(ppdBinary); err != nil {
		t.Skip("power-profiles-daemon not installed")
	}
	addr := bustest.Start(t)
	e := &env{t: t, addr: addr, polkit: bustest.StartPolkit(t, addr)}
	root := t.TempDir()
	acpi := filepath.Join(root, "sys/firmware/acpi")
	os.MkdirAll(acpi, 0o755)
	os.WriteFile(filepath.Join(acpi, "platform_profile_choices"), []byte("low-power balanced performance\n"), 0o644)
	os.WriteFile(filepath.Join(acpi, "platform_profile"), []byte("balanced\n"), 0o644)
	cmd := exec.Command(ppdBinary, "-v", "--disable-logind",
		"--block-driver=intel_pstate", "--block-driver=amd_pstate", "--block-driver=fake",
		"--block-action=trickle_charge", "--block-action=amdgpu_panel_power", "--block-action=amdgpu_dpm")
	cmd.Env = append(os.Environ(), "DBUS_SYSTEM_BUS_ADDRESS="+addr, "UMOCKDEV_DIR="+root)
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
		if t.Failed() {
			t.Logf("ppd output:\n%s", out.String())
		}
	})
	e.client = bustest.Connect(t, addr)
	eventually(t, "ppd on the bus", func() bool {
		var has bool
		e.client.BusObject().Call("org.freedesktop.DBus.NameHasOwner", 0, LegacyName).Store(&has)
		return has && e.client.Object(Name, Path).Call("org.freedesktop.DBus.Peer.Ping", 0).Err == nil
	})
	time.Sleep(100 * time.Millisecond) // let it finish probing drivers
	return e
}

// probe runs the same API scenario against either daemon and returns a
// trace of what a client observes. Values that legitimately differ (cookie
// numbers, driver names, ppd's own action list) are left out.
func probe(e *env) []string {
	var trace []string
	log := func(format string, args ...any) { trace = append(trace, fmt.Sprintf(format, args...)) }
	result := func(err error) string {
		if err == nil {
			return "ok"
		}
		return errName(err)
	}
	state := func(step string) {
		names := profileNames(e.get("Profiles"))
		holds := e.get("ActiveProfileHolds").([]map[string]dbus.Variant)
		log("%s: active=%v profiles=%v holds=%d legacy-active=%v", step, e.get("ActiveProfile"), names, len(holds), e.getOn(true, "ActiveProfile"))
	}
	call := func(legacy bool, method string, args ...any) *dbus.Call {
		return e.obj(legacy).Call(ifaceOf(legacy)+"."+method, 0, args...)
	}

	state("start")
	for _, legacy := range []bool{false, true} {
		for _, p := range []string{"Version", "PerformanceInhibited", "PerformanceDegraded", "Actions"} {
			log("%s.%s = %#v", ifaceOf(legacy), p, e.getOn(legacy, p))
		}
	}
	log("BatteryAware = %v", e.get("BatteryAware"))
	_, err := e.obj(false).GetProperty(Name + ".Foothebar")
	log("get unknown property: %s", result(err))
	log("set read-only property: %s", result(e.set("Version", "1.0")))
	log("set unknown property: %s", result(e.set("Foothebar", "x")))
	log("set invalid profile: %s", result(e.set("ActiveProfile", "turbo")))
	log("set profile of wrong type: %s", result(e.set("ActiveProfile", int32(1))))
	log("unknown method: %s", result(call(false, "Nope").Err))
	log("legacy SetActionEnabled: %s", result(call(true, "SetActionEnabled", "nope", true).Err))
	log("SetActionEnabled unknown: %s", result(call(false, "SetActionEnabled", "nope", true).Err))
	log("hold balanced: %s", result(call(false, "HoldProfile", "balanced", "", "").Err))
	log("release unknown: %s", result(call(false, "ReleaseProfile", uint32(4242)).Err))

	var perf, saver uint32
	log("hold performance: %s", result(call(false, "HoldProfile", "performance", "r", "a").Store(&perf)))
	state("held performance")
	log("set held profile: %s", result(e.set("ActiveProfile", "performance")))
	state("set held profile")
	log("hold power-saver on legacy: %s", result(call(true, "HoldProfile", "power-saver", "", "").Store(&saver)))
	state("held both")
	log("release performance: %s", result(call(false, "ReleaseProfile", perf).Err))
	state("released performance")
	log("set balanced: %s", result(e.set("ActiveProfile", "balanced")))
	state("set balanced")
	log("release released: %s", result(call(true, "ReleaseProfile", saver).Err))
	log("set power-saver: %s", result(e.set("ActiveProfile", "power-saver")))
	state("set power-saver")
	call(false, "HoldProfile", "performance", "", "").Store(&perf)
	state("held from power-saver")
	call(false, "ReleaseProfile", perf)
	state("released to power-saver")
	// ppd 0.30 ignores setting the active profile, so the release goes back to
	// power-saver. Its development version (96e23f2) selects it instead: when
	// that is released this step differs, and C23 needs a decision.
	log("hold performance again: %s", result(call(false, "HoldProfile", "performance", "", "").Store(&perf)))
	log("set held performance: %s", result(e.set("ActiveProfile", "performance")))
	state("set held performance")
	log("release held performance: %s", result(call(false, "ReleaseProfile", perf).Err))
	state("released held performance")

	log("set BatteryAware to current: %s", result(e.set("BatteryAware", true)))
	log("set BatteryAware false: %s", result(e.set("BatteryAware", false)))
	log("BatteryAware = %v", e.get("BatteryAware"))

	e.polkit.Deny()
	log("denied set: %s", result(e.set("ActiveProfile", "balanced")))
	log("denied hold: %s", result(call(false, "HoldProfile", "performance", "", "").Err))
	log("denied SetActionEnabled: %s", result(call(false, "SetActionEnabled", "nope", true).Err))
	log("denied BatteryAware: %s", result(e.set("BatteryAware", true)))
	state("end")
	return trace
}

// TestDifferential runs one scenario against the real ppd 0.30 and against
// pwrd's mirror and requires identical traces. Any difference must be fixed
// or become a documented deviation in docs/ppd-compat.md (and an exception
// here).
func TestDifferential(t *testing.T) {
	want := probe(startPPD(t))
	got := probe(setup(t, core.Balanced, core.SlimTip))
	if slices.Equal(got, want) {
		return
	}
	var b strings.Builder
	for i := range max(len(got), len(want)) {
		g, w := "", ""
		if i < len(got) {
			g = got[i]
		}
		if i < len(want) {
			w = want[i]
		}
		if g != w {
			fmt.Fprintf(&b, "\n ppd:  %s\n pwrd: %s", w, g)
		}
	}
	t.Errorf("pwrd differs from ppd:%s", b.String())
}
