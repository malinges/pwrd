// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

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

// startWatch runs watch over the bus and returns a channel that receives
// the summary of each notification shown.
func startWatch(t *testing.T, c *client, signals <-chan *dbus.Signal) <-chan string {
	t.Helper()
	shown := make(chan string, 10)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	update := c.alerter(func(n note) error { shown <- n.Summary; return nil })
	go func() { done <- watch(ctx, signals, c.props, update) }()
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

// A pwrd restart doesn't notify again for a condition that still holds.
// pwrd not running isn't worth a line; another failed read is.
func TestAlerterAcrossRestart(t *testing.T) {
	var shown []string
	var stderr strings.Builder
	c := client{stderr: &stderr}
	update := c.alerter(func(n note) error { shown = append(shown, n.Summary); return nil })
	refused := props(true, "ec", "ok")
	update(refused, nil)
	update(nil, errNotRunning)
	update(nil, errors.New("timeout"))
	update(refused, nil)
	update(props(false, "ec", "ok"), nil)
	update(refused, nil)
	if want := []string{"Charger refused", "Charger refused"}; !slices.Equal(shown, want) {
		t.Errorf("shown %v, want %v", shown, want)
	}
	if got := stderr.String(); got != "pwrctl: timeout\n" {
		t.Errorf("stderr %q", got)
	}
}

// End to end over the bus: once debounced, a refused charger reaches the
// notifier through PropertiesChanged.
func TestNotifyOnRefusal(t *testing.T) {
	c, rig, _ := setup(t, "")
	signals, err := subscribe(context.Background(), c.conn)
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
	signals, err := subscribe(context.Background(), c.conn)
	if err != nil {
		t.Fatal(err)
	}
	shown := startWatch(t, c, signals)
	rig.Power.Set(engine.PowerReading{Source: core.SlimTip, Detection: engine.DetectFallback, Reason: engine.ReasonDSDTChanged})
	expectShown(t, shown, "Charger detection degraded")
}
