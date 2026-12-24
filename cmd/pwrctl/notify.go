// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"fmt"
	"os/signal"
	"syscall"

	"github.com/godbus/dbus/v5"

	"github.com/malinges/pwrd/internal/api"
)

// notify runs until interrupted, showing a desktop notification each time
// the firmware refuses a charger. It is meant for a systemd user unit.
func (c client) notify() error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	show := c.notifier
	if show == nil {
		session, err := dbus.ConnectSessionBus()
		if err != nil {
			return fmt.Errorf("session bus: %w", err)
		}
		defer session.Close()
		show = newDesktopNotifier(session).show
	}
	signals, err := subscribe(c.conn)
	if err != nil {
		return err
	}
	return c.watchRefused(ctx, signals, show)
}

// subscribe asks for the signals that can change what pwrd reports:
// PropertiesChanged from pwrd, and pwrd's name changing owner, after which
// the property is read again. Subscribing comes before the first read, so
// no change falls between them.
func subscribe(conn *dbus.Conn) (<-chan *dbus.Signal, error) {
	if err := conn.AddMatchSignal(dbus.WithMatchSender(api.Name), dbus.WithMatchObjectPath(api.Path),
		dbus.WithMatchInterface("org.freedesktop.DBus.Properties"), dbus.WithMatchMember("PropertiesChanged")); err != nil {
		return nil, err
	}
	if err := conn.AddMatchSignal(dbus.WithMatchSender("org.freedesktop.DBus"), dbus.WithMatchInterface("org.freedesktop.DBus"),
		dbus.WithMatchMember("NameOwnerChanged"), dbus.WithMatchArg(0, api.Name)); err != nil {
		return nil, err
	}
	signals := make(chan *dbus.Signal, 16)
	conn.Signal(signals)
	return signals, nil
}

// watchRefused turns the ChargerRefused state into notifications: one each
// time it becomes true, including when it already is at startup. The last
// value survives pwrd restarts, so a restart doesn't notify again.
func (c client) watchRefused(ctx context.Context, signals <-chan *dbus.Signal, show func() error) error {
	var last bool
	see := func(refused bool) {
		if refused && !last {
			if err := show(); err != nil {
				fmt.Fprintln(c.stderr, "pwrctl: notification:", err)
			}
		}
		last = refused
	}
	read := func() {
		v, err := c.obj.GetProperty(api.Iface + ".ChargerRefused")
		if err != nil {
			// pwrd isn't running: its name appearing brings a new read.
			fmt.Fprintln(c.stderr, "pwrctl: read ChargerRefused:", err)
			return
		}
		if refused, ok := v.Value().(bool); ok {
			see(refused)
		}
	}
	read()
	for {
		select {
		case <-ctx.Done():
			return nil
		case sig, ok := <-signals:
			if !ok {
				return fmt.Errorf("system bus connection closed")
			}
			switch sig.Name {
			case "org.freedesktop.DBus.Properties.PropertiesChanged":
				if len(sig.Body) < 2 || sig.Body[0] != api.Iface {
					continue
				}
				changed, _ := sig.Body[1].(map[string]dbus.Variant)
				if v, ok := changed["ChargerRefused"]; ok {
					if refused, ok := v.Value().(bool); ok {
						see(refused)
					}
				}
			case "org.freedesktop.DBus.NameOwnerChanged":
				if len(sig.Body) == 3 && sig.Body[2] != "" {
					read()
				}
			}
		}
	}
}

// desktopNotifier shows notifications through the freedesktop notification
// service, each replacing the previous one so a flaky plug doesn't stack them.
type desktopNotifier struct {
	obj dbus.BusObject
	id  uint32
}

func newDesktopNotifier(session *dbus.Conn) *desktopNotifier {
	return &desktopNotifier{obj: session.Object("org.freedesktop.Notifications", "/org/freedesktop/Notifications")}
}

func (n *desktopNotifier) show() error {
	hints := map[string]dbus.Variant{"urgency": dbus.MakeVariant(byte(1))}
	return n.obj.Call("org.freedesktop.Notifications.Notify", 0,
		"pwrd", n.id, "battery-caution", "Charger refused",
		"The connected USB-C charger is too weak: the laptop runs on battery.",
		[]string{}, hints, int32(-1)).Store(&n.id)
}
