// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/godbus/dbus/v5"

	"github.com/malinges/pwrd/internal/api"
	"github.com/malinges/pwrd/internal/api/apitest"
	"github.com/malinges/pwrd/internal/bus/bustest"
	"github.com/malinges/pwrd/internal/core"
	"github.com/malinges/pwrd/internal/engine/enginetest"
)

func setup(t *testing.T, stdin string) (*client, *enginetest.Rig, *strings.Builder) {
	t.Helper()
	addr, rig := apitest.Start(t)
	var out strings.Builder
	c := newClient(bustest.Connect(t, addr), strings.NewReader(stdin), &out, &out)
	return &c, rig, &out
}

// A client's text can't drive the terminal.
func TestStatusIsSafe(t *testing.T) {
	c, rig, out := setup(t, "")
	reason := "play\x1b[2J\u202eevil\r"
	if _, err := rig.Engine.AddHold(context.Background(), core.Hold{Kind: core.HoldPerformance, ApplicationID: "game\a", Reason: reason}); err != nil {
		t.Fatal(err)
	}
	if err := run(c, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "by game\ufffd (play\ufffd[2J\ufffdevil\ufffd)") {
		t.Errorf("status:\n%s", out)
	}
}

// Status goes from the power source to what follows from it: the profiles it
// allows, the one running, and its CPU settings. The rest shows only if set.
func TestWriteStatus(t *testing.T) {
	type dict = map[string]dbus.Variant
	props := dict{
		"PowerSource":          dbus.MakeVariant("slim-tip"),
		"AdapterWatts":         dbus.MakeVariant(uint32(245)),
		"PowerSourceDetection": dbus.MakeVariant("ec"),
		"AvailableProfiles":    dbus.MakeVariant([]string{"balanced", "performance"}),
		"PlatformProfile":      dbus.MakeVariant("performance"),
		"SelectedProfile":      dbus.MakeVariant("balanced"),
		"SelectionCause":       dbus.MakeVariant(dict{"Kind": dbus.MakeVariant("external")}),
		"Cpu":                  dbus.MakeVariant(dict{"epp": dbus.MakeVariant("performance"), "max_temp": dbus.MakeVariant("68")}),
	}
	want := `source:    slim-tip, 245 W (detected by ec)
available: balanced, performance
profile:   performance (selected balanced by Fn+Q or another program)
cpu:       epp=performance max_temp=68
`
	check := func(name string) {
		t.Helper()
		var out strings.Builder
		writeStatus(&out, props)
		if out.String() != want {
			t.Errorf("%s:\n%swant:\n%s", name, &out, want)
		}
	}
	check("nothing set")

	hold := func(app string) dict {
		return dict{"Profile": dbus.MakeVariant("performance"), "ApplicationId": dbus.MakeVariant(app), "Reason": dbus.MakeVariant("play")}
	}
	props["Override"] = dbus.MakeVariant(dict{"boost": dbus.MakeVariant(false)})
	props["Holds"] = dbus.MakeVariant([]dict{hold("game"), hold("other")})
	props["LastError"] = dbus.MakeVariant("EIO")
	want += `override:  boost=false (suspended)
hold:      performance by game (play)
hold:      performance by other (play)
error:     EIO
`
	check("everything set")
}

// An older pwrd lacks properties: status still shows the others.
func TestStatusOfOlderPwrd(t *testing.T) {
	var out strings.Builder
	writeStatus(&out, map[string]dbus.Variant{
		"PlatformProfile": dbus.MakeVariant("balanced"), "SelectedProfile": dbus.MakeVariant("custom"),
	})
	if want := "profile:   balanced (selected custom by an unknown cause)\n"; !strings.Contains(out.String(), want) {
		t.Errorf("status:\n%swant %q", &out, want)
	}
}

func run(c *client, args []string) error {
	cmd, err := parseCommand(args)
	if err != nil {
		return err
	}
	return cmd(*c)
}

func TestSetAndStatus(t *testing.T) {
	c, rig, out := setup(t, "")
	if err := run(c, []string{"set", "custom"}); err != nil {
		t.Fatal(err)
	}
	if rig.Profile.Get() != core.Custom {
		t.Errorf("profile = %s", rig.Profile.Get())
	}
	if err := run(c, []string{"override", "boost=off", "epp=performance"}); err != nil {
		t.Fatal(err)
	}
	if err := run(c, []string{"status"}); err != nil {
		t.Fatal(err)
	}
	self := fmt.Sprintf("pwrctl.test[%d] through %s)", os.Getpid(), api.Iface)
	for _, want := range []string{"profile:   custom (selected custom by " + self, "source:    slim-tip (detected by ec)",
		"cpu:       governor=performance epp=performance boost=false", "override:  epp=performance boost=false (active)"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("status lacks %q:\n%s", want, out)
		}
	}
	status := out.String()
	out.Reset()
	if err := run(c, nil); err != nil || out.String() != status {
		t.Errorf("pwrctl with no command = %q, %v; want the status", out, err)
	}
	out.Reset()
	if err := run(c, []string{"override"}); err != nil || out.String() != "epp=performance boost=false (active)\n" {
		t.Errorf("override = %q, %v", out, err)
	}
	if err := run(c, []string{"override", "clear"}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := run(c, []string{"override"}); err != nil || out.String() != "none\n" {
		t.Errorf("override after clear = %q, %v", out, err)
	}
	if cmd, err := parseCommand([]string{"help"}); cmd != nil || err != nil {
		t.Errorf("help: %v", err)
	}
	if err := run(c, []string{"set", "turbo"}); err == nil {
		t.Error("set turbo succeeded")
	}
	for _, args := range [][]string{{"set"}, {"frobnicate"}, {"status", "x"}, {"config", "show"}, {"config", "frob"}, {"help", "x"}} {
		if _, err := parseCommand(args); !errors.Is(err, errUsage) {
			t.Errorf("%v: %v", args, err)
		}
	}
	if _, err := parseOverride([]string{"boost=maybe"}); err == nil {
		t.Error("boost=maybe accepted")
	}
	if _, err := parseOverride([]string{"epp"}); err == nil {
		t.Error("missing = accepted")
	}
}

func TestConfigEdit(t *testing.T) {
	c, rig, out := setup(t, "y\n")
	mine := "# mine\n" + strings.Replace(enginetest.ConfigText, "battery_aware = true", "battery_aware = false", 1)
	edits := []string{"version = 1\nbogus = 1\n", mine}
	c.editor = func(path string) error {
		next := edits[0]
		edits = edits[1:]
		return os.WriteFile(path, []byte(next), 0o600)
	}
	if err := run(c, []string{"config", "edit"}); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out.String(), "bogus") || !strings.Contains(out.String(), "Edit again?") {
		t.Errorf("invalid config not reported:\n%s", out)
	}
	_, configs := rig.Store.Saved()
	if len(configs) != 1 || string(configs[0]) != mine {
		t.Errorf("saved %q", configs)
	}
	out.Reset()
	if err := run(c, []string{"config"}); err != nil || !strings.HasPrefix(out.String(), "# mine") {
		t.Errorf("config = %q, %v", out, err)
	}
	out.Reset()
	if err := run(c, []string{"config", "resolve"}); err != nil ||
		!strings.Contains(out.String(), "battery_aware is off") || !strings.Contains(out.String(), "[balanced]\ngovernor") {
		t.Errorf("config resolve = %q, %v", out, err)
	}
}

func TestConfigEditDeclined(t *testing.T) {
	c, rig, _ := setup(t, "n\n")
	c.editor = func(path string) error { return os.WriteFile(path, []byte("version = 9\n"), 0o600) }
	err := run(c, []string{"config", "edit"})
	if err == nil || !strings.Contains(err.Error(), "your edit is in") {
		t.Errorf("err = %v", err)
	}
	if _, configs := rig.Store.Saved(); len(configs) != 0 {
		t.Error("saved")
	}
}

func TestConfigEditStale(t *testing.T) {
	c, rig, _ := setup(t, "")
	c.editor = func(path string) error {
		// Someone else replaces the config while we edit.
		st := rig.Status()
		if _, err := rig.Engine.ReplaceConfig(context.Background(), []byte("# theirs\n"+enginetest.ConfigText), st.Revision); err != nil {
			return err
		}
		return os.WriteFile(path, []byte(strings.Replace(enginetest.ConfigText, "remember_profile = true", "remember_profile = false", 1)), 0o600)
	}
	err := run(c, []string{"config", "edit"})
	var de dbus.Error
	if !errors.As(err, &de) || de.Name != api.ErrStaleRevision {
		t.Errorf("err = %v", err)
	}
}

// A config that was saved but not applied yet is not a lost edit.
func TestConfigEditNotApplied(t *testing.T) {
	c, rig, _ := setup(t, "")
	var edited string
	c.editor = func(path string) error {
		edited = path
		return os.WriteFile(path, []byte("# mine\n"+enginetest.ConfigText), 0o600)
	}
	rig.CPU.SetErr(errors.New("EIO"))
	err := run(c, []string{"config", "edit"})
	if err == nil || !strings.Contains(err.Error(), "config saved") || strings.Contains(err.Error(), "your edit is in") {
		t.Errorf("err = %v", err)
	}
	if _, err := os.Stat(edited); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("temporary file kept: %v", err)
	}
}

// The editor variable may carry arguments, and $VISUAL comes first.
func TestEditorVariables(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a file")
	t.Setenv("EDITOR", "false")
	t.Setenv("VISUAL", "sh -c 'echo edited > \"$1\"' sh")
	if err := (client{}).edit(path); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); string(b) != "edited\n" {
		t.Errorf("file = %q", b)
	}
	t.Setenv("VISUAL", "")
	if err := (client{}).edit(path); err == nil {
		t.Error("$EDITOR not used")
	}
}

func TestConfigEditUnchanged(t *testing.T) {
	c, rig, out := setup(t, "")
	c.editor = func(string) error { return nil }
	if err := run(c, []string{"config", "edit"}); err != nil || !strings.Contains(out.String(), "no changes") {
		t.Errorf("%v %s", err, out)
	}
	if _, configs := rig.Store.Saved(); len(configs) != 0 {
		t.Error("saved")
	}
}

func TestCauseText(t *testing.T) {
	v := func(s string) dbus.Variant { return dbus.MakeVariant(s) }
	for _, tc := range []struct {
		cause map[string]dbus.Variant
		want  string
	}{
		{map[string]dbus.Variant{"Kind": v("startup")}, "when pwrd started, as the firmware had it"},
		{map[string]dbus.Variant{"Kind": v("remembered")}, "as remembered for the power source"},
		{map[string]dbus.Variant{"Kind": v("external")}, "by Fn+Q or another program"},
		{map[string]dbus.Variant{"Kind": v("call"), "Interface": v("org.freedesktop.UPower.PowerProfiles"), "Client": v("noctalia[42]")},
			"by noctalia[42] through org.freedesktop.UPower.PowerProfiles"},
		{map[string]dbus.Variant{"Kind": v("future")}, "by future"},
	} {
		if got := causeText(tc.cause); got != tc.want {
			t.Errorf("causeText(%v) = %q, want %q", tc.cause, got, tc.want)
		}
	}
}

func TestStatusDegraded(t *testing.T) {
	c, _, _ := setup(t, "")
	props, err := c.pwrd.Props(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	props["PowerSource"], props["ChargerRefused"] = dbus.MakeVariant("battery"), dbus.MakeVariant(true)
	props["CpuNotManaged"] = dbus.MakeVariant(`amd-pstate status is "passive"`)
	props["MaxTempNotManaged"] = dbus.MakeVariant("ryzen_smu isn't loaded")
	var out strings.Builder
	writeStatus(&out, props)
	for _, want := range []string{"source:    battery, charger refused as too weak (detected by ec)",
		`max_freq=max max_temp=default (not applied: amd-pstate status is "passive") (max_temp not applied: ryzen_smu isn't loaded)`} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("status lacks %q:\n%s", want, out.String())
		}
	}
}
