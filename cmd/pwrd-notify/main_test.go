// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/malinges/pwrd/internal/api/apitest"
	"github.com/malinges/pwrd/internal/apiclient"
	"github.com/malinges/pwrd/internal/bus/bustest"
	"github.com/malinges/pwrd/internal/core"
	"github.com/malinges/pwrd/internal/engine"
	"github.com/malinges/pwrd/internal/engine/enginetest"
)

func props(refused bool, detection, reason string) map[string]dbus.Variant {
	return map[string]dbus.Variant{
		"ChargerRefused":             dbus.MakeVariant(refused),
		"PowerSourceDetection":       dbus.MakeVariant(detection),
		"PowerSourceDetectionReason": dbus.MakeVariant(reason),
	}
}

// A notification appears when a condition starts to hold or its message
// changes, never again while it stays the same.
func TestAlerts(t *testing.T) {
	refused, degraded := "Charger refused", "Charger detection degraded"
	steps := []struct {
		name  string
		props map[string]dbus.Variant
		want  []string // summaries shown
	}{
		{"start fine", props(false, "ec", "ok"), nil},
		{"refused", props(true, "ec", "ok"), []string{refused}},
		{"still refused", props(true, "ec", "ok"), nil},
		{"BIOS changed", props(true, "fallback", "dsdt-changed"), []string{degraded}},
		{"another reason", props(true, "fallback", "module-not-loaded"), []string{degraded}},
		{"unplugged", props(false, "fallback", "module-not-loaded"), nil},
		{"refused again", props(true, "fallback", "module-not-loaded"), []string{refused}},
		{"EC back", props(false, "ec", "ok"), nil},
		{"other model", props(false, "fallback", "dmi-mismatch"), nil},
		{"degraded again", props(false, "fallback", "read-error"), []string{degraded}},
	}
	var state alertState
	for _, step := range steps {
		var notes []note
		notes, state = state.update(step.props)
		var got []string
		for _, n := range notes {
			got = append(got, n.Summary)
		}
		if !slices.Equal(got, step.want) {
			t.Errorf("%s: shown %v, want %v", step.name, got, step.want)
		}
	}
}

func TestDegradedMessages(t *testing.T) {
	for _, reason := range []string{"dsdt-changed", "module-not-loaded", "debugfs-unavailable", "lockdown", "read-error", "from-the-future"} {
		n, on := detectionDegraded(props(false, "fallback", reason))
		if !on || n.Body == "" || n.Icon == "" {
			t.Errorf("%s: %+v, %v", reason, n, on)
		}
	}
}

// notifications is a desktop notification service.
type notifications struct {
	shown  chan shown
	lastID uint32
	refuse atomic.Bool // fail every call
}

type shown struct {
	summary  string
	replaces uint32
}

func (n *notifications) Notify(_ string, replaces uint32, _, summary, _ string, _ []string, _ map[string]dbus.Variant, _ int32) (uint32, *dbus.Error) {
	if n.refuse.Load() {
		return 0, dbus.MakeFailedError(errors.New("refused"))
	}
	n.shown <- shown{summary, replaces}
	if replaces != 0 {
		return replaces, nil
	}
	n.lastID++
	return n.lastID, nil
}

// start runs pwrd-notify against a test pwrd, with a notification service on
// the same bus.
func start(t *testing.T) (*enginetest.Rig, <-chan shown) {
	t.Helper()
	addr, rig := apitest.Start(t)
	session := bustest.Connect(t, addr)
	n := &notifications{shown: make(chan shown, 10)}
	if err := session.Export(n, "/org/freedesktop/Notifications", "org.freedesktop.Notifications"); err != nil {
		t.Fatal(err)
	}
	if _, err := session.RequestName("org.freedesktop.Notifications", dbus.NameFlagDoNotQueue); err != nil {
		t.Fatal(err)
	}
	system := bustest.Connect(t, addr)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	var stderr strings.Builder
	go func() { done <- run(ctx, system, session, &stderr) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil || stderr.Len() > 0 {
			t.Errorf("run: %v, stderr %q", err, &stderr)
		}
	})
	return rig, n.shown
}

func expectShown(t *testing.T, got <-chan shown, want shown) {
	t.Helper()
	select {
	case g := <-got:
		if g != want {
			t.Fatalf("shown %+v, want %+v", g, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("%+v not shown", want)
	}
	select {
	case g := <-got:
		t.Fatalf("unexpected notification %+v", g)
	case <-time.After(50 * time.Millisecond):
	}
}

// A pwrd restart doesn't notify again for a condition that still holds.
// pwrd not running isn't worth a line; another failed read is.
func TestAlerterAcrossRestart(t *testing.T) {
	var shown []string
	var stderr strings.Builder
	update := alerter(func(n note) { shown = append(shown, n.Summary) }, &stderr)
	refused := props(true, "ec", "ok")
	update(refused, nil)
	update(nil, apiclient.ErrNotRunning)
	update(nil, errors.New("timeout"))
	update(refused, nil)
	update(props(false, "ec", "ok"), nil)
	update(refused, nil)
	if want := []string{"Charger refused", "Charger refused"}; !slices.Equal(shown, want) {
		t.Errorf("shown %v, want %v", shown, want)
	}
	if got := stderr.String(); got != "pwrd-notify: timeout\n" {
		t.Errorf("stderr %q", got)
	}
}

// End to end over the bus: a refused charger, once debounced, and degraded
// detection each reach the desktop as their own notification, and a new
// message replaces the alert's previous one.
func TestRun(t *testing.T) {
	rig, got := start(t)
	reading := enginetest.EC(core.Battery)
	reading.ChargerRefused = true
	rig.Power.Set(reading)
	expectShown(t, got, shown{"Charger refused", 0})
	reading.Detection, reading.Reason = engine.DetectFallback, engine.ReasonDSDTChanged
	rig.Power.Set(reading)
	expectShown(t, got, shown{"Charger detection degraded", 0})
	reading.Reason = engine.ReasonReadError
	rig.Power.Set(reading)
	expectShown(t, got, shown{"Charger detection degraded", 2})
}

// An alert that can't be shown ends pwrd-notify with an error, so that systemd
// restarts it, and the new one shows it.
func TestRunShowFails(t *testing.T) {
	const name = "org.freedesktop.Notifications"
	for what, refuse := range map[string]bool{"service missing": false, "service refuses": true} {
		t.Run(what, func(t *testing.T) {
			addr, rig := apitest.Start(t)
			reading := enginetest.EC(core.SlimTip)
			reading.Detection, reading.Reason = engine.DetectFallback, engine.ReasonDSDTChanged
			rig.Power.Set(reading)

			session, system := bustest.Connect(t, addr), bustest.Connect(t, addr)
			n := &notifications{shown: make(chan shown, 10)}
			serve := func() {
				if err := session.Export(n, "/org/freedesktop/Notifications", name); err != nil {
					t.Fatal(err)
				}
				if _, err := session.RequestName(name, dbus.NameFlagDoNotQueue); err != nil {
					t.Fatal(err)
				}
			}
			if refuse {
				n.refuse.Store(true)
				serve()
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := run(ctx, system, session, io.Discard); err == nil || ctx.Err() != nil {
				t.Fatalf("run = %v, want the failure to show", err)
			}

			n.refuse.Store(false)
			serve()
			done := make(chan error, 1)
			go func() { done <- run(ctx, system, session, io.Discard) }()
			expectShown(t, n.shown, shown{"Charger detection degraded", 0})
			cancel()
			if err := <-done; err != nil {
				t.Errorf("run, stopped = %v", err)
			}
		})
	}
}
