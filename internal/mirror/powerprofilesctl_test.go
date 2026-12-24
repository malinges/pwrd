// SPDX-License-Identifier: GPL-3.0-or-later

package mirror

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/godbus/dbus/v5"

	"github.com/malinges/pwrd/internal/core"
)

// TestPowerprofilesctl drives the mirror with the real powerprofilesctl,
// which uses GDBus like most clients.
func TestPowerprofilesctl(t *testing.T) {
	bin, err := exec.LookPath("powerprofilesctl")
	if err != nil {
		t.Skip("powerprofilesctl not installed")
	}
	e := setup(t, core.Balanced, core.SlimTip)
	run := func(args ...string) (string, error) {
		cmd := exec.Command(bin, args...)
		cmd.Env = append(os.Environ(), "DBUS_SYSTEM_BUS_ADDRESS="+e.addr)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	must := func(args ...string) string {
		t.Helper()
		out, err := run(args...)
		if err != nil {
			t.Fatalf("powerprofilesctl %v: %v\n%s", args, err, out)
		}
		return out
	}

	if out := strings.TrimSpace(must("version")); !strings.Contains(out, "0.30") {
		t.Errorf("version = %q", out)
	}
	if out := strings.TrimSpace(must("get")); out != "balanced" {
		t.Errorf("get = %q", out)
	}
	list := must("list")
	for _, p := range []string{"performance:", "balanced:", "power-saver:"} {
		if !strings.Contains(list, p) {
			t.Errorf("list misses %s:\n%s", p, list)
		}
	}
	must("set", "power-saver")
	if got := e.rig.Profile.Get(); got != core.LowPower {
		t.Errorf("after set: file %s", got)
	}
	if _, err := run("set", "turbo"); err == nil {
		t.Error("set turbo succeeded")
	}

	launch := exec.Command(bin, "launch", "-p", "performance", "-r", "testing", "-i", "pwrd-test", "sleep", "2")
	launch.Env = append(os.Environ(), "DBUS_SYSTEM_BUS_ADDRESS="+e.addr)
	if err := launch.Start(); err != nil {
		t.Fatal(err)
	}
	eventually(t, "launch hold", func() bool { return e.get("ActiveProfile") == "performance" })
	holds := e.get("ActiveProfileHolds").([]map[string]dbus.Variant)
	if len(holds) != 1 || holds[0]["ApplicationId"].Value() != "pwrd-test" || holds[0]["Reason"].Value() != "testing" {
		t.Errorf("holds = %v", holds)
	}
	if err := launch.Wait(); err != nil {
		t.Fatalf("launch: %v", err)
	}
	eventually(t, "hold released", func() bool { return e.get("ActiveProfile") == "power-saver" })

	must("configure-battery-aware", "--disable")
	if got := e.get("BatteryAware"); got != false {
		t.Errorf("BatteryAware = %v", got)
	}
}
