// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/godbus/dbus/v5"

	"github.com/malinges/pwrd/internal/api"
	"github.com/malinges/pwrd/internal/bus"
	"github.com/malinges/pwrd/internal/bus/bustest"
	"github.com/malinges/pwrd/internal/core"
	"github.com/malinges/pwrd/internal/engine/enginetest"
)

func setup(t *testing.T, stdin string) (*client, *enginetest.Rig, *strings.Builder) {
	t.Helper()
	addr := bustest.Start(t)
	bustest.StartPolkit(t, addr)
	rig := enginetest.New(t, core.Balanced, core.SlimTip, core.Memory{})
	rig.Start()
	server := bustest.Connect(t, addr)
	a, err := api.Export(server, rig.Engine, bus.Polkit{Conn: server}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	// Emits PropertiesChanged, as cmd/pwrd runs it.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx, rig.Feed) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("api: %v", err)
		}
	})
	if _, err := server.RequestName(api.Name, dbus.NameFlagDoNotQueue); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	conn := bustest.Connect(t, addr)
	c := &client{conn: conn, obj: conn.Object(api.Name, api.Path),
		stdin: bufio.NewReader(strings.NewReader(stdin)), stdout: &out, stderr: &out}
	return c, rig, &out
}

func TestSetAndStatus(t *testing.T) {
	c, rig, out := setup(t, "")
	if err := c.run([]string{"set", "custom"}); err != nil {
		t.Fatal(err)
	}
	if rig.Profile.Get() != core.Custom {
		t.Errorf("profile = %s", rig.Profile.Get())
	}
	if err := c.run([]string{"override", "boost=off", "epp=performance"}); err != nil {
		t.Fatal(err)
	}
	if err := c.run([]string{"status"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"profile:   custom (selected custom)", "source:    slim-tip (detected by ec)",
		"cpu:       governor=performance epp=performance boost=false", "override:  epp=performance boost=false (active)"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("status lacks %q:\n%s", want, out)
		}
	}
	status := out.String()
	out.Reset()
	if err := c.run(nil); err != nil || out.String() != status {
		t.Errorf("pwrctl with no command = %q, %v; want the status", out, err)
	}
	out.Reset()
	if err := c.run([]string{"override"}); err != nil || out.String() != "epp=performance boost=false (active)\n" {
		t.Errorf("override = %q, %v", out, err)
	}
	if err := c.run([]string{"override", "clear"}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := c.run([]string{"override"}); err != nil || out.String() != "none\n" {
		t.Errorf("override after clear = %q, %v", out, err)
	}
	out.Reset()
	if err := c.run([]string{"help"}); err != nil || out.String() != usage {
		t.Errorf("help = %q, %v", out, err)
	}
	if err := c.run([]string{"set", "turbo"}); err == nil {
		t.Error("set turbo succeeded")
	}
	for _, args := range [][]string{{"set"}, {"frobnicate"}, {"status", "x"}, {"config", "show"}, {"config", "frob"}, {"help", "x"}} {
		if err := c.run(args); !errors.Is(err, errUsage) {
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
	if err := c.run([]string{"config", "edit"}); err != nil {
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
	out.Reset()
	if err := c.run([]string{"config"}); err != nil || !strings.HasPrefix(out.String(), "# mine") {
		t.Errorf("config = %q, %v", out, err)
	}
	out.Reset()
	if err := c.run([]string{"config", "resolve"}); err != nil ||
		!strings.Contains(out.String(), "battery_aware is off") || !strings.Contains(out.String(), "[balanced]\ngovernor") {
		t.Errorf("config resolve = %q, %v", out, err)
	}
}

func TestConfigEditDeclined(t *testing.T) {
	c, rig, _ := setup(t, "n\n")
	c.editor = func(path string) error { return os.WriteFile(path, []byte("version = 9\n"), 0o600) }
	err := c.run([]string{"config", "edit"})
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
	err := c.run([]string{"config", "edit"})
	var de dbus.Error
	if !errors.As(err, &de) || de.Name != api.ErrStaleRevision {
		t.Errorf("err = %v", err)
	}
}

func TestConfigEditUnchanged(t *testing.T) {
	c, rig, out := setup(t, "")
	c.editor = func(string) error { return nil }
	if err := c.run([]string{"config", "edit"}); err != nil || !strings.Contains(out.String(), "no changes") {
		t.Errorf("%v %s", err, out)
	}
	if _, configs := rig.Store.Saved(); len(configs) != 0 {
		t.Error("saved")
	}
}

func TestStatusChargerRefused(t *testing.T) {
	c, _, _ := setup(t, "")
	props, err := c.props()
	if err != nil {
		t.Fatal(err)
	}
	props["PowerSource"], props["ChargerRefused"] = dbus.MakeVariant("battery"), dbus.MakeVariant(true)
	var out strings.Builder
	writeStatus(&out, props)
	if want := "source:    battery, charger refused as too weak (detected by ec)"; !strings.Contains(out.String(), want) {
		t.Errorf("status lacks %q:\n%s", want, out.String())
	}
}
