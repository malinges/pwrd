// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/malinges/pwrd/internal/api"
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

func propertiesChanged(iface string, changed map[string]dbus.Variant) *dbus.Signal {
	return &dbus.Signal{Name: "org.freedesktop.DBus.Properties.PropertiesChanged",
		Body: []any{iface, changed, []string{}}}
}

// startWatch runs watch on signals and returns a channel that receives the
// summary of each notification shown.
func startWatch(t *testing.T, c *client, signals <-chan *dbus.Signal) <-chan string {
	t.Helper()
	shown := make(chan string, 10)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	update := c.alerter(func(n note) error { shown <- n.Summary; return nil })
	go func() { done <- c.watch(ctx, signals, update) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("watch: %v", err)
		}
	})
	return shown
}

func expectShown(t *testing.T, shown <-chan string, want ...string) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for _, w := range want {
		select {
		case got := <-shown:
			if got != w {
				t.Fatalf("shown %q, want %q", got, w)
			}
		case <-deadline:
			t.Fatalf("%q not shown", w)
		}
	}
	select {
	case got := <-shown:
		t.Fatalf("unexpected notification %q", got)
	case <-time.After(50 * time.Millisecond):
	}
}

// Changes merge into the properties read at start; other interfaces are
// ignored; a pwrd restart re-reads them without notifying again.
func TestWatchSignals(t *testing.T) {
	c, _, _ := setup(t, "")
	signals := make(chan *dbus.Signal)
	shown := startWatch(t, c, signals)
	expectShown(t, shown) // pwrd reports nothing wrong at start

	refused := map[string]dbus.Variant{"ChargerRefused": dbus.MakeVariant(true)}
	signals <- propertiesChanged(api.Iface, refused)
	expectShown(t, shown, "Charger refused")
	signals <- propertiesChanged(api.Iface, refused)
	signals <- propertiesChanged("org.example.Other", map[string]dbus.Variant{"ChargerRefused": dbus.MakeVariant(false)})
	signals <- propertiesChanged(api.Iface, map[string]dbus.Variant{"AdapterWatts": dbus.MakeVariant(uint32(0))})
	expectShown(t, shown)

	// pwrd restarted: the read (not refused, from the rig) resets the alert.
	signals <- &dbus.Signal{Name: "org.freedesktop.DBus.NameOwnerChanged", Body: []any{api.Name, "", ":1.99"}}
	signals <- propertiesChanged(api.Iface, refused)
	expectShown(t, shown, "Charger refused")
}

// End to end over the bus: once debounced, a refused charger reaches the
// notifier through PropertiesChanged.
func TestNotifyOnRefusal(t *testing.T) {
	c, rig, _ := setup(t, "")
	signals, err := subscribe(c.conn)
	if err != nil {
		t.Fatal(err)
	}
	shown := startWatch(t, c, signals)
	refused := enginetest.EC(core.Battery)
	refused.ChargerRefused = true
	rig.Power.Set(refused)
	expectShown(t, shown, "Charger refused")
}

// End to end over the bus: detection falling back on the supported laptop
// notifies at once (TestAlerts covers the reasons that don't).
func TestNotifyOnDegradedDetection(t *testing.T) {
	c, rig, _ := setup(t, "")
	signals, err := subscribe(c.conn)
	if err != nil {
		t.Fatal(err)
	}
	shown := startWatch(t, c, signals)
	rig.Power.Set(engine.PowerReading{Source: core.SlimTip, Detection: engine.DetectFallback, Reason: engine.ReasonDSDTChanged})
	expectShown(t, shown, "Charger detection degraded")
}
