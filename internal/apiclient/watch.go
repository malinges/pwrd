// SPDX-License-Identifier: GPL-3.0-or-later

package apiclient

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

// ErrNotRunning: nobody owns pwrd's bus name.
var ErrNotRunning = errors.New("pwrd isn't running")

// Watch calls update with pwrd's properties, read at start and again after
// every signal that they may have changed, or with why they couldn't be read:
// ErrNotRunning, or the read's error. It returns when ctx is done.
func (c Client) Watch(ctx context.Context, update func(map[string]dbus.Variant, error)) error {
	signals, err := subscribe(ctx, c.conn)
	if err != nil {
		return err
	}
	return watch(ctx, signals, c.Props, update)
}

// watch is Watch's loop. A signal only says that something changed: its
// content is ignored, so a lost, duplicated or reordered signal, or a failed
// read, is made good by the next one.
func watch(ctx context.Context, signals <-chan *dbus.Signal, read func(context.Context) (map[string]dbus.Variant, error), update func(map[string]dbus.Variant, error)) error {
	refresh := func() {
		props, err := read(ctx)
		if ctx.Err() != nil {
			return // stopping, so a failed read isn't news
		}
		switch {
		case NoOwner(err):
			err = ErrNotRunning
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
