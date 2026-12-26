// SPDX-License-Identifier: GPL-3.0-or-later

// Package logind watches systemd-logind for the system waking up.
package logind

import (
	"context"
	"errors"

	"github.com/godbus/dbus/v5"
)

const (
	manager         = "org.freedesktop.login1.Manager"
	prepareForSleep = "PrepareForSleep"
)

// WatchResume calls notify each time the system has woken up from sleep,
// until ctx is done.
func WatchResume(ctx context.Context, conn *dbus.Conn, notify func()) error {
	signals := make(chan *dbus.Signal, 16)
	conn.Signal(signals)
	defer conn.RemoveSignal(signals)
	if err := conn.AddMatchSignalContext(ctx, dbus.WithMatchSender("org.freedesktop.login1"),
		dbus.WithMatchInterface(manager), dbus.WithMatchMember(prepareForSleep)); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case s, ok := <-signals:
			if !ok {
				return errors.New("system bus connection closed")
			}
			// The connection also receives other signals. The argument is true
			// before sleep and false after it.
			if s.Name == manager+"."+prepareForSleep && len(s.Body) == 1 && s.Body[0] == false {
				notify()
			}
		}
	}
}
