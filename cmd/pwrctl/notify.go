// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"fmt"
	"os/signal"
	"syscall"

	"github.com/godbus/dbus/v5"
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

// degraded explains why charger detection is degraded, and false if it
// isn't.
func degraded(props map[string]dbus.Variant) (string, bool) {
	if detection, _ := props["PowerSourceDetection"].Value().(string); detection != "fallback" {
		return "", false
	}
	reason, _ := props["PowerSourceDetectionReason"].Value().(string)
	if reason == "dmi-mismatch" {
		return "", false
	}
	why, ok := degradedDetection[reason]
	if !ok {
		why = fmt.Sprintf("Detection fell back to sysfs (%s).", reason)
	}
	return why + " " + fallbackCost, true
}

// fallbackCost is what fallback detection costs on the supported laptop.
const fallbackCost = "pwrd can't tell USB-C alone from USB-C with the slim-tip charger, so its CPU settings may not match the mode the firmware runs."

func detectionDegraded(props map[string]dbus.Variant) (note, bool) {
	why, on := degraded(props)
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
	signals, err := subscribe(ctx, c.conn)
	if err != nil {
		return err
	}
	return watch(ctx, signals, c.props, c.alerter(show))
}

// alerter returns watch's update function for notify: it shows the alerts'
// notifications as they change. The state survives pwrd restarts, so a
// restart doesn't notify twice for the same condition.
func (c client) alerter(show func(note) error) func(map[string]dbus.Variant, error) {
	var state alertState
	return func(props map[string]dbus.Variant, err error) {
		if err != nil {
			if !errors.Is(err, errNotRunning) {
				fmt.Fprintln(c.stderr, "pwrctl:", err)
			}
			return
		}
		var notes []note
		notes, state = state.update(props)
		for _, n := range notes {
			if err := show(n); err != nil {
				fmt.Fprintln(c.stderr, "pwrctl: notification:", err)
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
	err := call(context.Background(), n.obj, "org.freedesktop.Notifications.Notify",
		"pwrd", n.ids[nt.Summary], nt.Icon, nt.Summary, nt.Body,
		[]string{}, hints, int32(-1)).Store(&id)
	if err == nil {
		n.ids[nt.Summary] = id
	}
	return err
}
