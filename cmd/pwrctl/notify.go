// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"fmt"
	"maps"
	"os/signal"
	"syscall"

	"github.com/godbus/dbus/v5"

	"github.com/malinges/pwrd/internal/api"
)

// note is one desktop notification.
type note struct {
	Summary, Icon, Body string
}

// alerts are the conditions pwrctl notify tells the user about, each
// derived from pwrd's properties and returning its notification while it
// holds. Each has its own notification.
var alerts = []func(props map[string]dbus.Variant) (note, bool){
	chargerRefused,
	detectionDegraded,
}

func chargerRefused(props map[string]dbus.Variant) (note, bool) {
	refused, _ := props["ChargerRefused"].Value().(bool)
	return note{
		Summary: "Charger refused",
		Icon:    "battery-caution",
		Body:    "The connected USB-C charger is too weak: the laptop runs on battery.",
	}, refused
}

// degradedDetection explains each fallback reason that means something is
// wrong on the supported laptop. dmi-mismatch isn't one: on another model,
// fallback detection is the normal mode.
var degradedDetection = map[string]string{
	"dsdt-changed":        "The BIOS changed, so the embedded controller's charger fields need checking again.",
	"module-not-loaded":   "The ec_sys module isn't loaded (modprobe@ec_sys.service).",
	"debugfs-unavailable": "debugfs isn't mounted, so the embedded controller can't be read.",
	"lockdown":            "Kernel lockdown blocks reading the embedded controller.",
	"read-error":          "The embedded controller can't be read.",
}

func detectionDegraded(props map[string]dbus.Variant) (note, bool) {
	if detection, _ := props["PowerSourceDetection"].Value().(string); detection != "fallback" {
		return note{}, false
	}
	reason, _ := props["PowerSourceDetectionReason"].Value().(string)
	if reason == "dmi-mismatch" {
		return note{}, false
	}
	why, ok := degradedDetection[reason]
	if !ok {
		why = fmt.Sprintf("Detection fell back to sysfs (%s).", reason)
	}
	return note{
		Summary: "Charger detection degraded",
		Icon:    "dialog-warning",
		Body:    why + " pwrd can't tell USB-C alone from USB-C with the slim-tip charger, so its CPU settings may not match the mode the firmware runs.",
	}, true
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

// notify runs until interrupted, showing a desktop notification each time
// one of the alerts starts to hold. It is meant for a systemd user unit.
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
	return c.watch(ctx, signals, show)
}

// subscribe asks for the signals that can change what pwrd reports:
// PropertiesChanged from pwrd, and pwrd's name changing owner, after which
// the properties are read again. Subscribing comes before the first read,
// so no change falls between them.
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

// watch keeps a copy of pwrd's properties, read whole at start and when pwrd
// (re)appears and updated by PropertiesChanged, and shows the alerts'
// notifications as they change. The state survives pwrd restarts, so a
// restart doesn't notify twice for the same condition.
func (c client) watch(ctx context.Context, signals <-chan *dbus.Signal, show func(note) error) error {
	var props map[string]dbus.Variant
	var state alertState
	evaluate := func() {
		var notes []note
		notes, state = state.update(props)
		for _, n := range notes {
			if err := show(n); err != nil {
				fmt.Fprintln(c.stderr, "pwrctl: notification:", err)
			}
		}
	}
	read := func() {
		all, err := c.props()
		if err != nil {
			// pwrd isn't running: its name appearing brings a new read.
			fmt.Fprintln(c.stderr, "pwrctl: read pwrd's properties:", err)
			return
		}
		props = all
		evaluate()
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
				if len(sig.Body) < 2 || sig.Body[0] != api.Iface || props == nil {
					continue
				}
				changed, _ := sig.Body[1].(map[string]dbus.Variant)
				maps.Copy(props, changed)
				evaluate()
			case "org.freedesktop.DBus.NameOwnerChanged":
				if len(sig.Body) == 3 && sig.Body[2] != "" {
					read()
				}
			}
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
	err := n.obj.Call("org.freedesktop.Notifications.Notify", 0,
		"pwrd", n.ids[nt.Summary], nt.Icon, nt.Summary, nt.Body,
		[]string{}, hints, int32(-1)).Store(&id)
	if err == nil {
		n.ids[nt.Summary] = id
	}
	return err
}
