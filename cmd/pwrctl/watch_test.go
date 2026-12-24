// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"testing/synctest"

	"github.com/godbus/dbus/v5"

	"github.com/malinges/pwrd/internal/api"
)

type reading struct {
	props map[string]dbus.Variant
	err   error
}

// Every signal brings a new read whatever it says, so a failed read or a
// stop is made good by the next signal.
func TestWatch(t *testing.T) {
	a := map[string]dbus.Variant{"X": dbus.MakeVariant("a")}
	b := map[string]dbus.Variant{"X": dbus.MakeVariant("b")}
	timeout := errors.New("timeout")
	gone := dbus.Error{Name: "org.freedesktop.DBus.Error.NameHasNoOwner"}
	steps := []struct {
		name string
		read reading
		want reading
	}{
		{"read fails", reading{nil, timeout}, reading{nil, timeout}},
		{"next signal recovers", reading{a, nil}, reading{a, nil}},
		{"pwrd gone", reading{nil, gone}, reading{nil, errNotRunning}},
		{"pwrd back", reading{b, nil}, reading{b, nil}},
	}
	synctest.Test(t, func(t *testing.T) {
		reads, updates := make(chan reading), make(chan reading)
		signals := make(chan *dbus.Signal)
		read := func(context.Context) (map[string]dbus.Variant, error) { r := <-reads; return r.props, r.err }
		update := func(props map[string]dbus.Variant, err error) { updates <- reading{props, err} }
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error)
		go func() { done <- watch(ctx, signals, read, update) }()
		for i, step := range steps {
			if i > 0 {
				signals <- &dbus.Signal{Name: "org.example.Anything"}
			}
			reads <- step.read
			got := <-updates
			if !reflect.DeepEqual(got.props, step.want.props) || !errors.Is(got.err, step.want.err) {
				t.Errorf("%s: %v, %v; want %v, %v", step.name, got.props, got.err, step.want.props, step.want.err)
			}
		}
		cancel()
		if err := <-done; err != nil {
			t.Errorf("watch: %v", err)
		}
	})
}

// Over the bus, reading a name nobody owns is errNotRunning.
func TestWatchNotRunning(t *testing.T) {
	c, _, _ := setup(t, "")
	c.obj = c.conn.Object("io.github.malinges.Absent", api.Path)
	ctx, cancel := context.WithCancel(context.Background())
	var got error
	update := func(_ map[string]dbus.Variant, err error) { got = err; cancel() }
	if err := watch(ctx, nil, c.props, update); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(got, errNotRunning) {
		t.Errorf("got %v, want %v", got, errNotRunning)
	}
}

// A read in progress is cancelled with watch and not reported, and a closed signal channel
// ends it with an error.
func TestWatchEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		reading := make(chan struct{})
		read := func(ctx context.Context) (map[string]dbus.Variant, error) {
			close(reading)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		done := make(chan error)
		go func() {
			done <- watch(ctx, nil, read, func(_ map[string]dbus.Variant, err error) { t.Errorf("cancelled read reported: %v", err) })
		}()
		<-reading
		cancel()
		if err := <-done; err != nil {
			t.Errorf("cancelled: %v", err)
		}

		signals := make(chan *dbus.Signal)
		close(signals)
		ok := func(context.Context) (map[string]dbus.Variant, error) { return nil, nil }
		if err := watch(context.Background(), signals, ok, func(map[string]dbus.Variant, error) {}); err == nil {
			t.Error("closed signal channel: no error")
		}
	})
}
