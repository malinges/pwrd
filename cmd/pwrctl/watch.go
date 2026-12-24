// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"fmt"
	"maps"

	"github.com/godbus/dbus/v5"

	"github.com/malinges/pwrd/internal/api"
)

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

// errStopped: pwrd's bus name lost its owner.
var errStopped = errors.New("pwrd stopped")

// watch keeps a copy of pwrd's properties, read whole at start and when pwrd
// (re)appears, and updated by PropertiesChanged. It calls update with a
// fresh copy each time, or with the error while there is none: the read
// failed, or errStopped. It returns when ctx is done.
func (c client) watch(ctx context.Context, signals <-chan *dbus.Signal, update func(map[string]dbus.Variant, error)) error {
	var props map[string]dbus.Variant
	read := func() {
		all, err := c.props()
		if err != nil {
			// pwrd isn't running: its name appearing brings a new read.
			props = nil
			update(nil, fmt.Errorf("read pwrd's properties: %w", err))
			return
		}
		props = all
		update(maps.Clone(props), nil)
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
				update(maps.Clone(props), nil)
			case "org.freedesktop.DBus.NameOwnerChanged":
				if len(sig.Body) != 3 {
					continue
				}
				if sig.Body[2] != "" {
					read()
				} else if props != nil {
					props = nil
					update(nil, errStopped)
				}
			}
		}
	}
}
