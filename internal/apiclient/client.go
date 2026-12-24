// SPDX-License-Identifier: GPL-3.0-or-later

// Package apiclient is the client side of pwrd's D-Bus interface, shared by
// pwrctl and pwrd-notify.
package apiclient

import (
	"context"
	"errors"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/malinges/pwrd/internal/api"
)

// callTimeout bounds every D-Bus call, so a hung pwrd, systemd or
// notification server can't hang its caller. It is the usual bus default.
const callTimeout = 25 * time.Second

// Call calls method on obj, giving up after callTimeout or when ctx is done.
func Call(ctx context.Context, obj dbus.BusObject, method string, args ...any) *dbus.Call {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel() // CallWithContext has waited for the reply
	return obj.CallWithContext(ctx, method, 0, args...)
}

// NoOwner reports whether err is the bus saying a name has no owner.
func NoOwner(err error) bool {
	var de dbus.Error
	return errors.As(err, &de) && (de.Name == "org.freedesktop.DBus.Error.NameHasNoOwner" ||
		de.Name == "org.freedesktop.DBus.Error.ServiceUnknown")
}

// Client talks to pwrd.
type Client struct {
	conn *dbus.Conn
	obj  dbus.BusObject
}

// New returns a client of the pwrd on conn, the system bus.
func New(conn *dbus.Conn) Client {
	return Client{conn: conn, obj: conn.Object(api.Name, api.Path)}
}

// Call calls one of pwrd's methods.
func (c Client) Call(ctx context.Context, method string, args ...any) *dbus.Call {
	return Call(ctx, c.obj, api.Iface+"."+method, args...)
}

// Props reads all of pwrd's properties.
func (c Client) Props(ctx context.Context) (map[string]dbus.Variant, error) {
	var props map[string]dbus.Variant
	err := Call(ctx, c.obj, "org.freedesktop.DBus.Properties.GetAll", api.Iface).Store(&props)
	return props, err
}

// Prop returns property k, or the zero value when pwrd doesn't have it: pwrd
// may be an older build than its client.
func Prop[T any](props map[string]dbus.Variant, k string) T {
	v, _ := props[k].Value().(T)
	return v
}
