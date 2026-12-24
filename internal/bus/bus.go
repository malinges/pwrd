// SPDX-License-Identifier: GPL-3.0-or-later

// Package bus holds what pwrd's two D-Bus layers share: a Properties
// implementation that knows the caller, polkit checks, standard errors, and
// unicast signals.
package bus

import (
	"context"
	"fmt"
	"reflect"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"

	"github.com/malinges/pwrd/internal/dbusapi"
)

// Standard D-Bus error names.
const (
	ErrFailed          = "org.freedesktop.DBus.Error.Failed"
	ErrInvalidArgs     = "org.freedesktop.DBus.Error.InvalidArgs"
	ErrAccessDenied    = "org.freedesktop.DBus.Error.AccessDenied"
	ErrUnknownMethod   = "org.freedesktop.DBus.Error.UnknownMethod"
	ErrUnknownProperty = "org.freedesktop.DBus.Error.UnknownProperty"
	ErrPropertyRO      = "org.freedesktop.DBus.Error.PropertyReadOnly"
	ErrUnknownIface    = "org.freedesktop.DBus.Error.UnknownInterface"
)

// Errorf builds a D-Bus error with a formatted message.
func Errorf(name, format string, args ...any) *dbus.Error {
	return dbus.NewError(name, []any{fmt.Sprintf(format, args...)})
}

// callTimeout bounds the handling of one method call, polkit's answer
// included. It is below the 25 s after which most clients give up.
const callTimeout = 20 * time.Second

// CallContext is the context for handling one method call; godbus passes none.
func CallContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), callTimeout)
}

// Export exports an object at path serving the contract interface iface:
// its methods, its properties and its introspection data.
func Export[S any](conn *dbus.Conn, path dbus.ObjectPath, iface string, methods any, props *Properties[S]) error {
	for _, e := range []struct {
		v     any
		iface string
	}{
		{methods, iface},
		{props, "org.freedesktop.DBus.Properties"},
		{introspect.Introspectable(dbusapi.NodeXML(iface)), "org.freedesktop.DBus.Introspectable"},
	} {
		if err := conn.Export(e.v, path, e.iface); err != nil {
			return err
		}
	}
	return nil
}

// Property is one D-Bus property, read from a snapshot of type S. Set is nil
// for read-only properties.
type Property[S any] struct {
	Get func(S) any
	Set func(sender dbus.Sender, v dbus.Variant) *dbus.Error
}

// Interface maps property names to properties, for one interface.
type Interface[S any] map[string]Property[S]

// Values evaluates every getter on one snapshot.
func (i Interface[S]) Values(s S) map[string]any {
	out := make(map[string]any, len(i))
	for name, prop := range i {
		out[name] = prop.Get(s)
	}
	return out
}

// Properties implements org.freedesktop.DBus.Properties for one object.
// Unlike godbus's prop package, Set sees the caller, which polkit needs, and
// every Get or GetAll reads one fresh snapshot, so a client that just changed
// something reads its own write.
type Properties[S any] struct {
	Snapshot func(context.Context) (S, error)
	Ifaces   map[string]Interface[S]
	// GDBusErrors reports unknown and read-only properties as InvalidArgs,
	// as GDBus does, instead of the specific standard names.
	GDBusErrors bool
}

func (p *Properties[S]) lookup(iface, name string) (Property[S], *dbus.Error) {
	props, ok := p.Ifaces[iface]
	if !ok {
		return Property[S]{}, Errorf(ErrUnknownIface, "No such interface '%s'", iface)
	}
	prop, ok := props[name]
	if !ok {
		return Property[S]{}, Errorf(p.errName(ErrUnknownProperty), "No such property '%s'", name)
	}
	return prop, nil
}

func (p *Properties[S]) snapshot() (S, *dbus.Error) {
	ctx, cancel := CallContext()
	defer cancel()
	s, err := p.Snapshot(ctx)
	if err != nil {
		return s, Errorf(ErrFailed, "%v", err)
	}
	return s, nil
}

func (p *Properties[S]) errName(name string) string {
	if p.GDBusErrors {
		return ErrInvalidArgs
	}
	return name
}

// Get implements org.freedesktop.DBus.Properties.Get.
func (p *Properties[S]) Get(iface, name string) (dbus.Variant, *dbus.Error) {
	prop, err := p.lookup(iface, name)
	if err != nil {
		return dbus.Variant{}, err
	}
	s, err := p.snapshot()
	if err != nil {
		return dbus.Variant{}, err
	}
	return dbus.MakeVariant(prop.Get(s)), nil
}

// GetAll implements org.freedesktop.DBus.Properties.GetAll.
func (p *Properties[S]) GetAll(iface string) (map[string]dbus.Variant, *dbus.Error) {
	props, ok := p.Ifaces[iface]
	if !ok {
		return nil, Errorf(ErrUnknownIface, "No such interface '%s'", iface)
	}
	s, err := p.snapshot()
	if err != nil {
		return nil, err
	}
	out := make(map[string]dbus.Variant, len(props))
	for name, v := range props.Values(s) {
		out[name] = dbus.MakeVariant(v)
	}
	return out, nil
}

// Set implements org.freedesktop.DBus.Properties.Set.
func (p *Properties[S]) Set(sender dbus.Sender, iface, name string, v dbus.Variant) *dbus.Error {
	prop, err := p.lookup(iface, name)
	if err != nil {
		return err
	}
	if prop.Set == nil {
		return Errorf(p.errName(ErrPropertyRO), "Property '%s' is not writable", name)
	}
	return prop.Set(sender, v)
}

// Emitter sends PropertiesChanged for one interface, each signal carrying
// the values that differ from those last sent: a change whose signal failed
// is in the next one. It is not safe for concurrent use.
type Emitter struct {
	send func(changed map[string]dbus.Variant) error
	sent map[string]any
}

// NewEmitter returns an Emitter for iface at path, whose clients have seen
// values.
func NewEmitter(conn *dbus.Conn, path dbus.ObjectPath, iface string, values map[string]any) *Emitter {
	send := func(changed map[string]dbus.Variant) error {
		return conn.Emit(path, "org.freedesktop.DBus.Properties.PropertiesChanged", iface, changed, []string{})
	}
	return &Emitter{send: send, sent: values}
}

// Emit sends what differs in values, if anything.
func (e *Emitter) Emit(values map[string]any) error {
	changed := map[string]dbus.Variant{}
	for name, v := range values {
		if old, ok := e.sent[name]; !ok || !reflect.DeepEqual(old, v) {
			changed[name] = dbus.MakeVariant(v)
		}
	}
	if len(changed) == 0 {
		return nil
	}
	if err := e.send(changed); err != nil {
		return err
	}
	e.sent = values
	return nil
}

// EmitTo sends a signal to one destination only, as GDBus does for ppd's
// ProfileReleased.
func EmitTo(conn *dbus.Conn, dest string, path dbus.ObjectPath, iface, member string, values ...any) error {
	msg := &dbus.Message{
		Type: dbus.TypeSignal,
		Headers: map[dbus.HeaderField]dbus.Variant{
			dbus.FieldPath:        dbus.MakeVariant(path),
			dbus.FieldInterface:   dbus.MakeVariant(iface),
			dbus.FieldMember:      dbus.MakeVariant(member),
			dbus.FieldDestination: dbus.MakeVariant(dest),
		},
		Body: values,
	}
	if len(values) > 0 {
		msg.Headers[dbus.FieldSignature] = dbus.MakeVariant(dbus.SignatureOf(values...))
	}
	call := conn.Send(msg, nil)
	return call.Err
}
