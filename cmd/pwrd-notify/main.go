// SPDX-License-Identifier: GPL-3.0-or-later

// Command pwrd-notify shows a desktop notification when the firmware refuses
// a charger or charger detection degrades. It is meant for a systemd user unit.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/godbus/dbus/v5"

	"github.com/malinges/pwrd/internal/apiclient"
)

func main() {
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: pwrd-notify\nShows desktop notifications about pwrd until stopped; see pwrd-notify(1).")
	}
	flag.Parse()
	if flag.NArg() > 0 {
		flag.Usage()
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := connectAndRun(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "pwrd-notify:", err)
		os.Exit(1)
	}
}

func connectAndRun(ctx context.Context) error {
	system, err := dbus.ConnectSystemBus()
	if err != nil {
		return fmt.Errorf("system bus: %w", err)
	}
	defer system.Close()
	session, err := dbus.ConnectSessionBus()
	if err != nil {
		return fmt.Errorf("session bus: %w", err)
	}
	defer session.Close()
	return run(ctx, system, session, os.Stderr)
}

// run shows a desktop notification each time one of the alerts starts to
// hold, until ctx is done or one can't be shown. Starting again is the retry:
// it shows every alert that still holds.
func run(ctx context.Context, system, session *dbus.Conn, stderr io.Writer) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	var showErr error
	notifier := newDesktopNotifier(session)
	show := func(n note) {
		if err := notifier.show(n); err != nil {
			showErr = errors.Join(showErr, fmt.Errorf("show %q: %w", n.Summary, err))
			stop()
		}
	}
	err := apiclient.New(system).Watch(ctx, alerter(show, stderr))
	return errors.Join(showErr, err)
}

// note is one desktop notification.
type note struct {
	Summary, Icon, Body string
}

// alerts are the conditions pwrd-notify tells the user about, each
// derived from pwrd's properties and returning its notification while it
// holds. Each has its own notification.
var alerts = []func(props map[string]dbus.Variant) (note, bool){
	chargerRefused,
	detectionDegraded,
}

func chargerRefused(props map[string]dbus.Variant) (note, bool) {
	return note{
		Summary: "Charger refused",
		Icon:    "battery-caution",
		Body:    "The connected USB-C charger is too weak: the laptop runs on battery.",
	}, apiclient.Prop[bool](props, "ChargerRefused")
}

func detectionDegraded(props map[string]dbus.Variant) (note, bool) {
	why, on := apiclient.DetectionDegraded(props)
	return note{Summary: "Charger detection degraded", Icon: "dialog-warning", Body: why}, on
}

// alertState remembers what each alert last showed, so a notification
// appears when a condition starts to hold or its message changes, and not
// again while it stays the same.
type alertState []string

// update returns the notifications to show for props, and the new state.
func (s alertState) update(props map[string]dbus.Variant) ([]note, alertState) {
	next := make(alertState, len(alerts))
	var show []note
	for i, check := range alerts {
		n, on := check(props)
		if !on {
			continue
		}
		next[i] = n.Body
		if i >= len(s) || s[i] != n.Body {
			show = append(show, n)
		}
	}
	return show, next
}

// alerter returns the update function for Watch: it shows the alerts'
// notifications as they change. The state survives pwrd restarts, so a
// restart doesn't notify twice for the same condition.
func alerter(show func(note), stderr io.Writer) func(map[string]dbus.Variant, error) {
	var state alertState
	return func(props map[string]dbus.Variant, err error) {
		if err != nil {
			if !errors.Is(err, apiclient.ErrNotRunning) {
				fmt.Fprintln(stderr, "pwrd-notify:", err)
			}
			return
		}
		var notes []note
		notes, state = state.update(props)
		for _, n := range notes {
			show(n)
		}
	}
}

// desktopNotifier shows notifications through the freedesktop notification
// service. Each alert has its own notification, which replaces its previous
// one so a flaky plug doesn't stack them.
type desktopNotifier struct {
	obj dbus.BusObject
	ids map[string]uint32 // by summary
}

func newDesktopNotifier(session *dbus.Conn) *desktopNotifier {
	return &desktopNotifier{
		obj: session.Object("org.freedesktop.Notifications", "/org/freedesktop/Notifications"),
		ids: map[string]uint32{},
	}
}

func (n *desktopNotifier) show(nt note) error {
	hints := map[string]dbus.Variant{"urgency": dbus.MakeVariant(byte(1))}
	var id uint32
	err := apiclient.Call(context.Background(), n.obj, "org.freedesktop.Notifications.Notify",
		"pwrd", n.ids[nt.Summary], nt.Icon, nt.Summary, nt.Body,
		[]string{}, hints, int32(-1)).Store(&id)
	if err == nil {
		n.ids[nt.Summary] = id
	}
	return err
}
