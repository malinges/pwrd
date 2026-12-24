// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/malinges/pwrd/internal/api"
	"github.com/malinges/pwrd/internal/bus/bustest"
	"github.com/malinges/pwrd/internal/core"
	"github.com/malinges/pwrd/internal/engine/enginetest"
)

func propertiesChanged(iface string, refused bool) *dbus.Signal {
	return &dbus.Signal{Name: "org.freedesktop.DBus.Properties.PropertiesChanged",
		Body: []any{iface, map[string]dbus.Variant{"ChargerRefused": dbus.MakeVariant(refused)}, []string{}}}
}

// startWatch runs watchRefused on signals and returns a channel that
// receives one value per notification shown.
func startWatch(t *testing.T, c *client, signals <-chan *dbus.Signal) <-chan struct{} {
	t.Helper()
	shown := make(chan struct{}, 10)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.watchRefused(ctx, signals, func() error { shown <- struct{}{}; return nil }) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("watchRefused: %v", err)
		}
	})
	return shown
}

func expectShown(t *testing.T, shown <-chan struct{}, want int) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for range want {
		select {
		case <-shown:
		case <-deadline:
			t.Fatalf("fewer than %d notifications", want)
		}
	}
	select {
	case <-shown:
		t.Fatalf("more than %d notifications", want)
	case <-time.After(50 * time.Millisecond):
	}
}

// One notification per false-to-true edge; a pwrd restart re-reads the
// property without notifying again for the same refusal.
func TestWatchRefusedEdges(t *testing.T) {
	c, _, _ := setup(t, "")
	signals := make(chan *dbus.Signal)
	shown := startWatch(t, c, signals)
	expectShown(t, shown, 0) // pwrd reports false at startup

	signals <- propertiesChanged(api.Iface, true)
	expectShown(t, shown, 1)
	signals <- propertiesChanged(api.Iface, true)
	signals <- propertiesChanged("org.example.Other", false)
	signals <- propertiesChanged("org.example.Other", true)
	expectShown(t, shown, 0)
	signals <- propertiesChanged(api.Iface, false)
	signals <- propertiesChanged(api.Iface, true)
	expectShown(t, shown, 1)

	// pwrd restarted: the read (false, from the rig) resets the edge.
	signals <- &dbus.Signal{Name: "org.freedesktop.DBus.NameOwnerChanged", Body: []any{api.Name, "", ":1.99"}}
	signals <- propertiesChanged(api.Iface, true)
	expectShown(t, shown, 1)
}

// End to end over the bus: a refused charger, once debounced, reaches the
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
	expectShown(t, shown, 1)
}

// notifications is a mock notification service recording replaced ids.
type notifications struct{ replaces chan uint32 }

func (n notifications) Notify(_ string, replaces uint32, _, _, _ string, _ []string, _ map[string]dbus.Variant, _ int32) (uint32, *dbus.Error) {
	n.replaces <- replaces
	return 7, nil
}

func TestDesktopNotifierReplaces(t *testing.T) {
	addr := bustest.Start(t)
	service := bustest.Connect(t, addr)
	mock := notifications{make(chan uint32, 2)}
	if err := service.Export(mock, "/org/freedesktop/Notifications", "org.freedesktop.Notifications"); err != nil {
		t.Fatal(err)
	}
	if _, err := service.RequestName("org.freedesktop.Notifications", dbus.NameFlagDoNotQueue); err != nil {
		t.Fatal(err)
	}
	n := newDesktopNotifier(bustest.Connect(t, addr))
	for _, want := range []uint32{0, 7} {
		if err := n.show(); err != nil {
			t.Fatal(err)
		}
		if got := <-mock.replaces; got != want {
			t.Errorf("replaces %d, want %d", got, want)
		}
	}
}
