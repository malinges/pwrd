// SPDX-License-Identifier: GPL-3.0-or-later

// Package mirror serves power-profiles-daemon 0.30's D-Bus API on top of the
// engine: org.freedesktop.UPower.PowerProfiles and the legacy
// net.hadess.PowerProfiles. It is a translation layer only; docs/ppd-compat.md
// is its contract, and the rule IDs cited here (Cnn, Dn) refer to it.
package mirror

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"

	"github.com/malinges/pwrd/internal/bus"
	"github.com/malinges/pwrd/internal/core"
	"github.com/malinges/pwrd/internal/dbusapi"
	"github.com/malinges/pwrd/internal/engine"
)

// Bus names, paths and the polkit namespace, as ppd uses them.
const (
	Name       = dbusapi.UPower
	Path       = dbus.ObjectPath("/org/freedesktop/UPower/PowerProfiles")
	LegacyName = dbusapi.Hadess
	LegacyPath = dbus.ObjectPath("/net/hadess/PowerProfiles")

	actionPrefix = "org.freedesktop.UPower.PowerProfiles."
	// Version is the ppd API version the mirror clones (C16).
	Version = "0.30"
)

// Engine is what the mirror needs from the engine.
type Engine interface {
	Status(ctx context.Context) (engine.Status, error)
	SetProfileUnlessCurrent(ctx context.Context, p core.Profile) error
	AddHold(ctx context.Context, h core.Hold) (core.Cookie, error)
	ReleaseHold(ctx context.Context, c core.Cookie) error
	ReleaseOwner(ctx context.Context, owner string) error
	SetBatteryAware(ctx context.Context, on bool) error
}

// Mirror is the ppd compatibility layer. Create it with Export.
type Mirror struct {
	conn *dbus.Conn
	eng  Engine
	auth bus.Authorizer
	log  *slog.Logger

	objects []*object

	mu sync.Mutex
	// holdIface records which object each hold was taken on, so
	// ProfileReleased comes from the same one (C36).
	holdIface map[core.Cookie]*object
}

// object is one of the two exported objects.
type object struct {
	m      *Mirror
	path   dbus.ObjectPath
	iface  string
	modern bool
	props  bus.Interface[engine.Status]
	// last holds the values last emitted, owned by Run.
	last map[string]any
}

// Export exports both objects on conn; it does not request the bus names.
func Export(conn *dbus.Conn, eng Engine, auth bus.Authorizer, log *slog.Logger) (*Mirror, error) {
	m := &Mirror{conn: conn, eng: eng, auth: auth, log: log, holdIface: map[core.Cookie]*object{}}
	for _, o := range []*object{
		{m: m, path: Path, iface: Name, modern: true},
		{m: m, path: LegacyPath, iface: LegacyName},
	} {
		o.props = o.properties()
		var methods any = legacyMethods{o}
		if o.modern {
			methods = modernMethods{legacyMethods{o}}
		}
		props := &bus.Properties[engine.Status]{
			Snapshot:    m.status,
			GDBusErrors: true, // C19
			Ifaces:      map[string]bus.Interface[engine.Status]{o.iface: o.props},
		}
		for _, e := range []struct {
			v     any
			iface string
		}{
			{methods, o.iface},
			{props, "org.freedesktop.DBus.Properties"},
			{introspect.Introspectable(dbusapi.NodeXML(o.iface)), "org.freedesktop.DBus.Introspectable"},
		} {
			if err := conn.Export(e.v, o.path, e.iface); err != nil {
				return nil, err
			}
		}
		m.objects = append(m.objects, o)
	}
	return m, nil
}

func (m *Mirror) status() (engine.Status, *dbus.Error) {
	st, err := m.eng.Status(context.Background())
	if err != nil {
		return st, bus.Errorf(bus.ErrFailed, "%v", err)
	}
	return st, nil
}

// Run emits PropertiesChanged on both objects (C18) and ProfileReleased to
// holders (C36) as the engine's status changes, and releases the holds of
// clients that leave the bus (C38). It returns when ctx is done.
func (m *Mirror) Run(ctx context.Context, feed *engine.Feed) error {
	if err := m.conn.AddMatchSignalContext(ctx,
		dbus.WithMatchSender("org.freedesktop.DBus"), dbus.WithMatchMember("NameOwnerChanged")); err != nil {
		return err
	}
	signals := make(chan *dbus.Signal, 64)
	m.conn.Signal(signals)
	defer m.conn.RemoveSignal(signals)

	st, _ := feed.Take()
	for _, o := range m.objects {
		o.last = o.props.Values(st)
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case sig := <-signals:
			m.nameOwnerChanged(ctx, sig)
		case <-feed.C():
			st, released := feed.Take()
			m.released(released)
			for _, o := range m.objects {
				now := o.props.Values(st)
				if err := bus.EmitChanged(m.conn, o.path, o.iface, bus.Changed(o.last, now)); err != nil {
					m.log.Warn("PropertiesChanged not sent", "path", o.path, "err", err)
				}
				o.last = now
			}
		}
	}
}

func (m *Mirror) nameOwnerChanged(ctx context.Context, sig *dbus.Signal) {
	if sig.Name != "org.freedesktop.DBus.NameOwnerChanged" || len(sig.Body) != 3 {
		return
	}
	name, _ := sig.Body[0].(string)
	newOwner, _ := sig.Body[2].(string)
	if newOwner == "" && name != "" && name[0] == ':' {
		if err := m.eng.ReleaseOwner(ctx, name); err != nil && !errors.Is(err, engine.ErrNotApplied) {
			m.log.Warn("holds of a vanished client not released", "owner", name, "err", err)
		}
	}
}

func (m *Mirror) released(released []core.Released) {
	for _, r := range released {
		m.mu.Lock()
		o, ok := m.holdIface[r.Cookie]
		delete(m.holdIface, r.Cookie)
		m.mu.Unlock()
		if !ok {
			// Every hold is added by HoldProfile, which records it first.
			m.log.Error("released hold was never recorded", "cookie", r.Cookie)
			continue
		}
		if err := bus.EmitTo(m.conn, r.Hold.Owner, o.path, o.iface, "ProfileReleased", uint32(r.Cookie)); err != nil {
			m.log.Warn("ProfileReleased not sent", "owner", r.Hold.Owner, "err", err)
		}
	}
}

// Translation between ppd's three profiles and platform profiles.

var ppdNames = map[core.Profile]string{
	core.LowPower:    "power-saver",
	core.Balanced:    "balanced",
	core.Performance: "performance",
	core.MaxPower:    "performance", // D1
	core.Custom:      "performance", // D1
}

var ppdProfiles = []struct {
	name     string
	platform core.Profile
}{{"power-saver", core.LowPower}, {"balanced", core.Balanced}, {"performance", core.Performance}}

func fromPPD(name string) (core.Profile, bool) {
	for _, p := range ppdProfiles {
		if p.name == name {
			return p.platform, true
		}
	}
	return 0, false
}

func available(st engine.Status, p core.Profile) bool { return slices.Contains(st.Available, p) }

func (o *object) properties() bus.Interface[engine.Status] {
	str := func(v string) func(engine.Status) any { return func(engine.Status) any { return v } }
	props := bus.Interface[engine.Status]{
		// C10, D2: the running profile, always available.
		"ActiveProfile": {
			Get: func(st engine.Status) any { return ppdNames[st.Desired.Running] },
			Set: o.setActiveProfile,
		},
		"PerformanceInhibited": {Get: str("")}, // C11
		"PerformanceDegraded":  {Get: str("")}, // C12
		"Profiles":             {Get: profilesValue},
		"Actions":              {Get: func(engine.Status) any { return []string{} }}, // C14, D5
		"ActiveProfileHolds":   {Get: holdsValue},
		"Version":              {Get: str(Version)},
	}
	if o.modern {
		props["ActionsInfo"] = bus.Property[engine.Status]{Get: func(engine.Status) any { return []map[string]dbus.Variant{} }}
		props["BatteryAware"] = bus.Property[engine.Status]{ // C17
			Get: func(st engine.Status) any { return st.Config.BatteryAware },
			Set: o.setBatteryAware,
		}
	}
	return props
}

// profilesValue is C13 and D2.
func profilesValue(st engine.Status) any {
	out := []map[string]dbus.Variant{}
	for _, p := range ppdProfiles {
		if !available(st, p.platform) {
			continue
		}
		out = append(out, map[string]dbus.Variant{
			"Profile":        dbus.MakeVariant(p.name),
			"CpuDriver":      dbus.MakeVariant("amd_pstate"),
			"PlatformDriver": dbus.MakeVariant("platform_profile"),
			"Driver":         dbus.MakeVariant("multiple"),
		})
	}
	return out
}

// holdsValue is C15.
func holdsValue(st engine.Status) any {
	out := []map[string]dbus.Variant{}
	for _, h := range st.Holds {
		out = append(out, map[string]dbus.Variant{
			"ApplicationId": dbus.MakeVariant(h.Hold.ApplicationID),
			"Profile":       dbus.MakeVariant(ppdNames[h.Hold.Kind.Profile()]),
			"Reason":        dbus.MakeVariant(h.Hold.Reason),
		})
	}
	return out
}

// setActiveProfile is C20-C24.
func (o *object) setActiveProfile(sender dbus.Sender, v dbus.Variant) *dbus.Error {
	ctx := context.Background()
	if err := o.m.auth.Check(ctx, sender, actionPrefix+"switch-profile"); err != nil {
		return err
	}
	name, ok := v.Value().(string)
	if !ok {
		return bus.Errorf(bus.ErrInvalidArgs, "ActiveProfile must be a string")
	}
	p, ok := fromPPD(name)
	if !ok {
		return bus.Errorf(bus.ErrFailed, "Invalid profile name '%s'", name)
	}
	st, err := o.m.status()
	if err != nil {
		return err
	}
	if !available(st, p) {
		return bus.Errorf(bus.ErrFailed, "Cannot switch to unavailable profile '%s'", name)
	}
	if err := o.m.eng.SetProfileUnlessCurrent(ctx, p); err != nil {
		return bus.Errorf(bus.ErrFailed, "%v", err)
	}
	return nil
}

// setBatteryAware is C40-C42.
func (o *object) setBatteryAware(sender dbus.Sender, v dbus.Variant) *dbus.Error {
	ctx := context.Background()
	if err := o.m.auth.Check(ctx, sender, actionPrefix+"configure-battery-aware"); err != nil {
		return err
	}
	on, ok := v.Value().(bool)
	if !ok {
		return bus.Errorf(bus.ErrInvalidArgs, "BatteryAware must be a boolean")
	}
	err := o.m.eng.SetBatteryAware(ctx, on)
	switch {
	case errors.Is(err, engine.ErrUnchanged):
		s := "FALSE"
		if on {
			s = "TRUE"
		}
		return bus.Errorf(bus.ErrFailed, "battery_aware is already set to %s", s)
	case err != nil:
		return bus.Errorf(bus.ErrFailed, "%v", err)
	}
	return nil
}

// legacyMethods are the methods both interfaces have.
type legacyMethods struct{ o *object }

// HoldProfile is C30-C34.
func (l legacyMethods) HoldProfile(sender dbus.Sender, profile, reason, appID string) (uint32, *dbus.Error) {
	o := l.o
	ctx := context.Background()
	if err := o.m.auth.Check(ctx, sender, actionPrefix+"hold-profile"); err != nil {
		return 0, err
	}
	var kind core.HoldKind
	switch profile {
	case "performance":
		kind = core.HoldPerformance
	case "power-saver":
		kind = core.HoldPowerSaver
	default:
		return 0, bus.Errorf(bus.ErrInvalidArgs, "Only profiles 'performance' and 'power-saver' can be a hold profile")
	}
	// Holding mu until the cookie is recorded makes a release that races
	// with this call wait for the record, so its signal isn't lost.
	o.m.mu.Lock()
	cookie, err := o.m.eng.AddHold(ctx, core.Hold{Kind: kind, Reason: reason, ApplicationID: appID, Owner: string(sender)})
	if cookie != 0 {
		o.m.holdIface[cookie] = o
	}
	o.m.mu.Unlock()
	switch {
	case errors.Is(err, core.ErrUnavailable):
		return 0, bus.Errorf(bus.ErrInvalidArgs, "Cannot hold profile '%s' as it is not available", profile)
	case cookie == 0:
		return 0, bus.Errorf(bus.ErrFailed, "%v", err)
	}
	// The holder may have left before its hold existed, so its
	// NameOwnerChanged came too early to release it (C38).
	var owner string
	if err := o.m.conn.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.GetNameOwner", 0, string(sender)).Store(&owner); err != nil {
		o.m.eng.ReleaseOwner(ctx, string(sender))
	}
	return uint32(cookie), nil
}

// ReleaseProfile is C35.
func (l legacyMethods) ReleaseProfile(cookie uint32) *dbus.Error {
	err := l.o.m.eng.ReleaseHold(context.Background(), core.Cookie(cookie))
	switch {
	case errors.Is(err, core.ErrNoHold):
		return bus.Errorf(bus.ErrInvalidArgs, "No hold with cookie  %d", cookie)
	case err != nil && !errors.Is(err, engine.ErrNotApplied):
		return bus.Errorf(bus.ErrFailed, "%v", err)
	}
	return nil
}

// modernMethods adds the method only the modern interface has (C44).
type modernMethods struct{ legacyMethods }

// SetActionEnabled is C45: no action exists.
func (m modernMethods) SetActionEnabled(sender dbus.Sender, action string, _ bool) *dbus.Error {
	if err := m.o.m.auth.Check(context.Background(), sender, actionPrefix+"configure-action"); err != nil {
		return err
	}
	return bus.Errorf(bus.ErrInvalidArgs, "No such action '%s'", action)
}
