// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/godbus/dbus/v5"

	"github.com/malinges/pwrd/internal/api"
)

// subscribe asks for the signals that can change what pwrd reports:
// PropertiesChanged from pwrd, and pwrd's name changing owner. Subscribing
// comes before the first read, so no change falls between them.
func subscribe(ctx context.Context, conn *dbus.Conn) (<-chan *dbus.Signal, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	if err := conn.AddMatchSignalContext(ctx, dbus.WithMatchSender(api.Name), dbus.WithMatchObjectPath(api.Path),
		dbus.WithMatchInterface("org.freedesktop.DBus.Properties"), dbus.WithMatchMember("PropertiesChanged")); err != nil {
		return nil, err
	}
	if err := conn.AddMatchSignalContext(ctx, dbus.WithMatchSender("org.freedesktop.DBus"), dbus.WithMatchInterface("org.freedesktop.DBus"),
		dbus.WithMatchMember("NameOwnerChanged"), dbus.WithMatchArg(0, api.Name)); err != nil {
		return nil, err
	}
	signals := make(chan *dbus.Signal, 16)
	conn.Signal(signals)
	return signals, nil
}

// errNotRunning: nobody owns pwrd's bus name.
var errNotRunning = errors.New("pwrd isn't running")

// noOwner reports whether err is the bus saying a name has no owner.
func noOwner(err error) bool {
	var de dbus.Error
	return errors.As(err, &de) && (de.Name == "org.freedesktop.DBus.Error.NameHasNoOwner" ||
		de.Name == "org.freedesktop.DBus.Error.ServiceUnknown")
}

// watch calls update with pwrd's properties, read at start and again after
// every signal, or with why they couldn't be read: errNotRunning, or the
// read's error. A signal only says that something changed: its content is
// ignored, so a lost, duplicated or reordered signal, or a failed read,
// is made good by the next one. It returns when ctx is done.
func watch(ctx context.Context, signals <-chan *dbus.Signal, read func(context.Context) (map[string]dbus.Variant, error), update func(map[string]dbus.Variant, error)) error {
	refresh := func() {
		props, err := read(ctx)
		if ctx.Err() != nil {
			return // stopping, so a failed read isn't news
		}
		switch {
		case noOwner(err):
			err = errNotRunning
		case err != nil:
			err = fmt.Errorf("read pwrd's properties: %w", err)
		}
		update(props, err)
	}
	refresh()
	for {
		select {
		case <-ctx.Done():
			return nil
		case _, ok := <-signals:
			if !ok {
				return fmt.Errorf("system bus connection closed")
			}
			refresh()
		}
	}
}
