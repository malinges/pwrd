// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/malinges/pwrd/internal/bus"
	"github.com/malinges/pwrd/internal/bus/bustest"
	"github.com/malinges/pwrd/internal/core"
	"github.com/malinges/pwrd/internal/dbusapi/dbusapitest"
	"github.com/malinges/pwrd/internal/engine/enginetest"
)

type env struct {
	t      *testing.T
	polkit *bustest.Polkit
	rig    *enginetest.Rig
	client *dbus.Conn
	obj    dbus.BusObject
}

func setup(t *testing.T, p core.Profile, src core.Source) *env {
	t.Helper()
	addr := bustest.Start(t)
	e := &env{t: t, polkit: bustest.StartPolkit(t, addr), rig: enginetest.New(t, p, src, core.Memory{})}
	e.rig.Start()
	server := bustest.Connect(t, addr)
	a, err := Export(server, e.rig.Engine, bus.Polkit{Conn: server}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx, e.rig.Feed) }()
	t.Cleanup(func() { cancel(); <-done })
	if reply, err := server.RequestName(Name, dbus.NameFlagDoNotQueue); err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		t.Fatalf("own name: %v %v", reply, err)
	}
	e.client = bustest.Connect(t, addr)
	e.obj = e.client.Object(Name, Path)
	return e
}

func (e *env) get(name string) any {
	e.t.Helper()
	v, err := e.obj.GetProperty(Iface + "." + name)
	if err != nil {
		e.t.Fatalf("Get %s: %v", name, err)
	}
	return v.Value()
}

func (e *env) call(method string, args ...any) *dbus.Call {
	return e.obj.Call(Iface+"."+method, 0, args...)
}

func wantErr(t *testing.T, err error, name string) {
	t.Helper()
	var de dbus.Error
	if !errors.As(err, &de) || de.Name != name {
		t.Fatalf("error %v, want %s", err, name)
	}
}

func TestIntrospection(t *testing.T) {
	e := setup(t, core.Balanced, core.SlimTip)
	dbusapitest.CheckServed(t, e.obj, Iface)
}

func TestPropertyErrors(t *testing.T) {
	e := setup(t, core.Balanced, core.SlimTip)
	_, err := e.obj.GetProperty(Iface + ".Nope")
	wantErr(t, err, bus.ErrUnknownProperty)
	wantErr(t, e.obj.SetProperty(Iface+".PowerSource", dbus.MakeVariant("battery")), bus.ErrPropertyRO)
	_, err = e.obj.GetProperty("org.example.Nope.X")
	wantErr(t, err, bus.ErrUnknownIface)
}

func TestStatusProperties(t *testing.T) {
	e := setup(t, core.Custom, core.USBC)
	for name, want := range map[string]any{
		"PlatformProfile":            "balanced",
		"SelectedProfile":            "custom",
		"SelectionCause":             map[string]dbus.Variant{"Kind": dbus.MakeVariant("startup")},
		"AvailableProfiles":          []string{"low-power", "balanced"},
		"PowerSource":                "usb-c",
		"PowerSourceDetection":       "ec",
		"PowerSourceDetectionReason": "ok",
		"OverrideActive":             false,
		"LastError":                  "",
		"CpuNotManaged":              "",
		"MaxTempNotManaged":          "",
		"Version":                    Version,
	} {
		if got := e.get(name); !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %#v, want %#v", name, got, want)
		}
	}
	cpu := e.get("Cpu").(map[string]dbus.Variant)
	if cpu["governor"].Value() != "powersave" || cpu["epp"].Value() != "balance_performance" || cpu["max_freq"].Value() != "max" {
		t.Errorf("Cpu = %v", cpu)
	}
}

func TestSetProfile(t *testing.T) {
	e := setup(t, core.Balanced, core.SlimTip)
	if err := e.call("SetProfile", "max-power").Err; err != nil {
		t.Fatal(err)
	}
	if got := e.get("PlatformProfile"); got != "max-power" {
		t.Errorf("PlatformProfile = %v", got)
	}
	if got := e.rig.Profile.Get(); got != core.MaxPower {
		t.Errorf("file = %v", got)
	}
	cause := e.get("SelectionCause").(map[string]dbus.Variant)
	if cause["Kind"].Value() != "call" || cause["Interface"].Value() != Iface ||
		!strings.HasSuffix(cause["Client"].Value().(string), fmt.Sprintf("[%d]", os.Getpid())) {
		t.Errorf("SelectionCause = %v, want a call from this process", cause)
	}
	wantErr(t, e.call("SetProfile", "turbo").Err, bus.ErrInvalidArgs)
	e.polkit.Deny()
	wantErr(t, e.call("SetProfile", "balanced").Err, bus.ErrAccessDenied)
	if !slices.Contains(e.polkit.Checks(), "io.github.malinges.Pwrd.set-profile") {
		t.Errorf("checks %v", e.polkit.Checks())
	}
}

func TestSetProfileNotApplied(t *testing.T) {
	e := setup(t, core.Balanced, core.SlimTip)
	e.rig.Writer.SetErr(errors.New("EIO"))
	wantErr(t, e.call("SetProfile", "performance").Err, ErrNotApplied)
	if got := e.get("LastError"); !strings.Contains(got.(string), "EIO") {
		t.Errorf("LastError = %q", got)
	}
}

func TestOverride(t *testing.T) {
	e := setup(t, core.Balanced, core.SlimTip)
	sigs := bustest.Signals(t, e.client)
	o := map[string]dbus.Variant{"boost": dbus.MakeVariant(false), "max_freq": dbus.MakeVariant("3000000"), "max_temp": dbus.MakeVariant("65")}
	if err := e.call("SetOverride", o).Err; err != nil {
		t.Fatal(err)
	}
	if got := e.get("Override"); !reflect.DeepEqual(got, o) {
		t.Errorf("Override = %v", got)
	}
	if e.get("OverrideActive") != true || e.rig.CPU.Get().Boost {
		t.Error("override not applied")
	}
	timeout := time.After(5 * time.Second)
	for got := false; !got; {
		select {
		case s := <-sigs:
			if s.Name == "org.freedesktop.DBus.Properties.PropertiesChanged" {
				_, got = s.Body[1].(map[string]dbus.Variant)["OverrideActive"]
			}
		case <-timeout:
			t.Fatal("no PropertiesChanged for OverrideActive")
		}
	}
	if err := e.call("ClearOverride").Err; err != nil {
		t.Fatal(err)
	}
	if got := e.get("Override").(map[string]dbus.Variant); len(got) != 0 || !e.rig.CPU.Get().Boost {
		t.Errorf("after clear: %v", got)
	}
}

func TestOverrideErrors(t *testing.T) {
	e := setup(t, core.Balanced, core.SlimTip)
	for name, o := range map[string]map[string]dbus.Variant{
		"unknown key":   {"turbo": dbus.MakeVariant(true)},
		"wrong type":    {"boost": dbus.MakeVariant("yes")},
		"unknown value": {"epp": dbus.MakeVariant("fast")},
		"bad max":       {"max_freq": dbus.MakeVariant(uint32(3000000))},
		"low temp":      {"max_temp": dbus.MakeVariant("6")},
	} {
		if err := e.call("SetOverride", o).Err; err == nil {
			t.Errorf("%s: accepted", name)
		} else {
			wantErr(t, err, bus.ErrInvalidArgs)
		}
	}
	wantErr(t, e.call("SetOverride", map[string]dbus.Variant{"governor": dbus.MakeVariant("performance")}).Err, ErrInvalidConfig)
	wantErr(t, e.call("SetOverride", map[string]dbus.Variant{}).Err, ErrInvalidConfig)
}

func TestConfig(t *testing.T) {
	e := setup(t, core.Balanced, core.SlimTip)
	var text, rev string
	if err := e.call("GetConfig").Store(&text, &rev); err != nil {
		t.Fatal(err)
	}
	if rev != e.get("ConfigRevision") || !strings.Contains(text, "version = 1") {
		t.Fatalf("GetConfig = %q, %s", text, rev)
	}
	wantErr(t, e.call("ReplaceConfig", text, "stale").Err, ErrStaleRevision)
	wantErr(t, e.call("ReplaceConfig", "version = 9\n", rev).Err, ErrInvalidConfig)
	mine := "# mine\n" + strings.Replace(enginetest.ConfigText, "battery_aware = true", "battery_aware = false", 1)
	var newRev string
	if err := e.call("ReplaceConfig", mine, rev).Store(&newRev); err != nil {
		t.Fatal(err)
	}
	if newRev == rev || e.get("ConfigRevision") != newRev {
		t.Errorf("revision %s -> %s", rev, newRev)
	}
	if err := e.call("GetConfig").Store(&text, &rev); err != nil || text != mine {
		t.Errorf("GetConfig after replace = %q, %v", text, err)
	}
	e.rig.Store.SetErr(errors.New("EROFS"))
	wantErr(t, e.call("ReplaceConfig", mine+"# more\n", newRev).Err, ErrNotSaved)
	e.rig.Store.SetErr(nil)
	e.rig.CPU.SetErr(errors.New("EIO"))
	wantErr(t, e.call("ReplaceConfig", mine+"# more\n", newRev).Err, ErrNotApplied)
	if e.get("ConfigRevision") == newRev {
		t.Error("NotApplied, but the config was not kept")
	}
	e.polkit.Deny()
	wantErr(t, e.call("ReplaceConfig", mine, newRev).Err, bus.ErrAccessDenied)
}
