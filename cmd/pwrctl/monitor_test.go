// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/malinges/pwrd/internal/api"
	"github.com/malinges/pwrd/internal/core"
)

func hold(profile, app string) map[string]dbus.Variant {
	return map[string]dbus.Variant{"Profile": dbus.MakeVariant(profile),
		"ApplicationId": dbus.MakeVariant(app), "Reason": dbus.MakeVariant("game")}
}

func with(props map[string]dbus.Variant, changes map[string]any) map[string]dbus.Variant {
	out := maps.Clone(props)
	for k, v := range changes {
		out[k] = dbus.MakeVariant(v)
	}
	return out
}

func withoutKey(props map[string]dbus.Variant, key string) map[string]dbus.Variant {
	out := maps.Clone(props)
	delete(out, key)
	return out
}

func TestDescribe(t *testing.T) {
	c, _, _ := setup(t, "")
	start, err := c.props()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"selected balanced when pwrd started, as the firmware had it",
		"firmware runs balanced",
		"available: low-power, balanced, performance, max-power, custom",
		"power source: slim-tip",
		"detected by ec",
		"dGPU power level: 0",
		"cpu: governor=powersave epp=balance_performance boost=true min_freq=lowest_nonlinear max_freq=max",
		"override: none",
		"config revision: " + start["ConfigRevision"].Value().(string),
		"error: none",
	}
	if got := describe(nil, start); !slices.Equal(got, want) {
		t.Errorf("first describe:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	game := hold("performance", "game")
	call := map[string]dbus.Variant{"Kind": dbus.MakeVariant("call"),
		"Interface": dbus.MakeVariant(api.Iface), "Client": dbus.MakeVariant("pwrctl[7]")}
	for _, step := range []struct {
		name     string
		from, to map[string]dbus.Variant
		want     []string
	}{
		{"nothing", start, start, nil},
		{"selection", start, with(start, map[string]any{"SelectedProfile": "custom", "SelectionCause": call}),
			[]string{"selected custom by pwrctl[7] through " + api.Iface}},
		{"refused charger", start, with(start, map[string]any{"PowerSource": "battery", "AdapterWatts": uint32(0), "ChargerRefused": true}),
			[]string{"power source: battery, charger refused as too weak"}},
		{"two alike holds", start, with(start, map[string]any{"Holds": []map[string]dbus.Variant{game, game}}),
			[]string{"hold added: performance by game (game)", "hold added: performance by game (game)"}},
		{"one released", with(start, map[string]any{"Holds": []map[string]dbus.Variant{game, game}}),
			with(start, map[string]any{"Holds": []map[string]dbus.Variant{game}}),
			[]string{"hold released: performance by game (game)"}},
		{"error cleared", with(start, map[string]any{"LastError": "EIO"}), start, []string{"error: none"}},
		{"unknown property", start, with(start, map[string]any{"FutureThing": "x"}), []string{"FutureThing: x"}},
		{"older pwrd", nil, withoutKey(start, "CpuNotManaged"), slices.DeleteFunc(slices.Clone(want), func(l string) bool {
			return strings.HasPrefix(l, "cpu: ")
		})},
	} {
		if got := describe(step.from, step.to); !slices.Equal(got, step.want) {
			t.Errorf("%s: %q, want %q", step.name, got, step.want)
		}
	}
}

func TestMonitorState(t *testing.T) {
	a := map[string]dbus.Variant{"FutureThing": dbus.MakeVariant("a")}
	b := map[string]dbus.Variant{"FutureThing": dbus.MakeVariant("b")}
	steps := []struct {
		name  string
		props map[string]dbus.Variant
		err   error
		want  []string
	}{
		{"not running at start", nil, errors.New("no owner"), []string{"pwrd unavailable: no owner"}},
		{"still not", nil, errors.New("no owner"), nil},
		{"appears", a, nil, []string{"pwrd started", "FutureThing: a"}},
		{"changes", b, nil, []string{"FutureThing: b"}},
		{"stops", nil, errStopped, []string{"pwrd stopped"}},
		{"restarts unchanged", b, nil, []string{"pwrd started"}},
	}
	var s monitorState
	for _, step := range steps {
		var got []string
		got, s = s.update(step.props, step.err)
		if !slices.Equal(got, step.want) {
			t.Errorf("%s: %q, want %q", step.name, got, step.want)
		}
	}
}

// lines is a writer that sends each line written, for a printer running in
// another goroutine.
type lines chan string

func (l lines) Write(p []byte) (int, error) {
	for line := range strings.Lines(string(p)) {
		l <- strings.TrimSuffix(line, "\n")
	}
	return len(p), nil
}

func expectLine(t *testing.T, got lines, want string) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case l := <-got:
			if strings.HasSuffix(l, " "+want) {
				return
			}
		case <-deadline:
			t.Fatalf("no line %q", want)
		}
	}
}

// End to end over the bus: Fn+Q and a hold reach the monitor as lines, and
// pwrd's name losing its owner reads as a stop.
func TestMonitor(t *testing.T) {
	c, rig, _ := setup(t, "")
	out := make(lines, 64)
	c.stdout = out
	signals, err := subscribe(c.conn)
	if err != nil {
		t.Fatal(err)
	}
	relay := make(chan *dbus.Signal, 16)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.watch(ctx, relay, c.printer()) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("watch: %v", err)
		}
	})
	go func() {
		for {
			select {
			case s := <-signals:
				relay <- s
			case <-ctx.Done():
				return
			}
		}
	}()

	expectLine(t, out, "error: none") // the first state, in full
	rig.Profile.Set(core.LowPower)    // Fn+Q
	expectLine(t, out, "selected low-power by Fn+Q or another program")
	if _, err := rig.Engine.AddHold(context.Background(), core.Hold{Kind: core.HoldPerformance, ApplicationID: "game", Reason: "play"}); err != nil {
		t.Fatal(err)
	}
	expectLine(t, out, "hold added: performance by game (play)")
	relay <- &dbus.Signal{Name: "org.freedesktop.DBus.NameOwnerChanged", Body: []any{api.Name, ":1.1", ""}}
	expectLine(t, out, "pwrd stopped")
	relay <- &dbus.Signal{Name: "org.freedesktop.DBus.NameOwnerChanged", Body: []any{api.Name, "", ":1.1"}}
	expectLine(t, out, "pwrd started")
}
