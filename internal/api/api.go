// SPDX-License-Identifier: GPL-3.0-or-later

// Package api serves pwrd's native D-Bus interface, io.github.malinges.Pwrd1,
// whose contract is internal/dbusapi/io.github.malinges.Pwrd1.xml.
package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"runtime/debug"
	"slices"
	"strings"

	"github.com/godbus/dbus/v5"

	"github.com/malinges/pwrd/internal/bus"
	"github.com/malinges/pwrd/internal/core"
	"github.com/malinges/pwrd/internal/dbusapi"
	"github.com/malinges/pwrd/internal/engine"
)

// Bus name, path, interface and errors.
const (
	Name  = "io.github.malinges.Pwrd"
	Path  = dbus.ObjectPath("/io/github/malinges/Pwrd")
	Iface = dbusapi.Pwrd

	ErrInvalidConfig = Iface + ".Error.InvalidConfig"
	ErrStaleRevision = Iface + ".Error.StaleRevision"
	// ErrNotSaved: nothing changed. ErrNotApplied: the change is kept, and
	// applying it is retried.
	ErrNotSaved   = Iface + ".Error.NotSaved"
	ErrNotApplied = Iface + ".Error.NotApplied"

	actionPrefix = "io.github.malinges.Pwrd."
)

// Version is this build's version as Go stamps it from version control: a
// pseudo-version, with "+dirty" for a modified tree. pwrd serves it as the
// Version property, and pwrctl doctor compares it with its own.
var Version = func() string {
	if bi, ok := debug.ReadBuildInfo(); ok {
		return bi.Main.Version
	}
	return ""
}()

// Engine is what the API needs from the engine.
type Engine interface {
	Status(ctx context.Context) (engine.Status, error)
	SetProfile(ctx context.Context, p core.Profile, c core.Caller) error
	SetOverride(ctx context.Context, p core.CPUPatch) error
	ClearOverride(ctx context.Context) error
	ReplaceConfig(ctx context.Context, text []byte, expected string) (string, error)
}

// API is the exported object.
type API struct {
	conn  *dbus.Conn
	eng   Engine
	auth  bus.Authorizer
	log   *slog.Logger
	props bus.Interface[engine.Status]
}

// Export exports the object on conn; it does not request the bus name.
func Export(conn *dbus.Conn, eng Engine, auth bus.Authorizer, log *slog.Logger) (*API, error) {
	a := &API{conn: conn, eng: eng, auth: auth, log: log, props: properties()}
	props := &bus.Properties[engine.Status]{
		Snapshot: eng.Status,
		Ifaces:   map[string]bus.Interface[engine.Status]{Iface: a.props},
	}
	if err := bus.Export(conn, Path, Iface, methods{a}, props); err != nil {
		return nil, err
	}
	return a, nil
}

// Run emits PropertiesChanged as the engine's status changes, until ctx is done.
func (a *API) Run(ctx context.Context, feed *engine.Feed) error {
	st, _ := feed.Take()
	emitter := bus.NewEmitter(a.conn, Path, Iface, a.props.Values(st))
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-feed.C():
			st, _ := feed.Take()
			if err := emitter.Emit(a.props.Values(st)); err != nil {
				a.log.Warn("PropertiesChanged not sent", "err", err)
			}
		}
	}
}

func properties() bus.Interface[engine.Status] {
	get := func(f func(engine.Status) any) bus.Property[engine.Status] {
		return bus.Property[engine.Status]{Get: f}
	}
	return bus.Interface[engine.Status]{
		"Version":                    get(func(engine.Status) any { return Version }),
		"PlatformProfile":            get(func(st engine.Status) any { return st.Desired.Running.String() }),
		"SelectedProfile":            get(func(st engine.Status) any { return st.Selected.String() }),
		"SelectionCause":             get(causeValue),
		"AvailableProfiles":          get(func(st engine.Status) any { return profileNames(st.Available) }),
		"PowerSource":                get(func(st engine.Status) any { return st.Source.String() }),
		"ChargerRefused":             get(func(st engine.Status) any { return st.ChargerRefused }),
		"PowerSourceDetection":       get(func(st engine.Status) any { return st.Power.Detection.String() }),
		"PowerSourceDetectionReason": get(func(st engine.Status) any { return st.Power.Reason.String() }),
		"AdapterWatts":               get(func(st engine.Status) any { return st.Power.AdapterWatts }),
		"GpuPowerLevel":              get(func(st engine.Status) any { return uint32(st.Power.GPULevel) }),
		"Cpu":                        get(func(st engine.Status) any { return patchDict(st.Desired.CPU.Patch()) }),
		"CpuNotManaged":              get(func(st engine.Status) any { return st.CPUNotManaged }),
		"MaxTempNotManaged":          get(func(st engine.Status) any { return st.MaxTempNotManaged }),
		"Override":                   get(func(st engine.Status) any { return patchDict(st.Override) }),
		"OverrideActive":             get(func(st engine.Status) any { return st.Desired.OverrideApplied }),
		"Holds":                      get(holdsValue),
		"ConfigRevision":             get(func(st engine.Status) any { return st.Revision }),
		"LastError":                  get(func(st engine.Status) any { return st.LastError }),
	}
}

func profileNames(ps []core.Profile) []string {
	out := make([]string, 0, len(ps))
	for _, p := range ps {
		out = append(out, p.String())
	}
	return out
}

func holdsValue(st engine.Status) any {
	out := []map[string]dbus.Variant{}
	for _, h := range st.Holds {
		out = append(out, map[string]dbus.Variant{
			"Profile":       dbus.MakeVariant(h.Hold.Kind.Profile().String()),
			"Reason":        dbus.MakeVariant(h.Hold.Reason),
			"ApplicationId": dbus.MakeVariant(h.Hold.ApplicationID),
		})
	}
	return out
}

func causeValue(st engine.Status) any {
	c := st.SelectionCause
	out := map[string]dbus.Variant{"Kind": dbus.MakeVariant(c.Kind.String())}
	if c.Kind == core.CauseCall {
		out["Interface"] = dbus.MakeVariant(c.Caller.Interface)
		out["Client"] = dbus.MakeVariant(c.Caller.Client)
	}
	return out
}

// patchDict renders CPU settings with the contract's keys.
func patchDict(p core.CPUPatch) map[string]dbus.Variant {
	out := map[string]dbus.Variant{}
	if p.Governor != nil {
		out["governor"] = dbus.MakeVariant(p.Governor.String())
	}
	if p.EPP != nil {
		out["epp"] = dbus.MakeVariant(p.EPP.String())
	}
	if p.Boost != nil {
		out["boost"] = dbus.MakeVariant(*p.Boost)
	}
	if p.MinFreq != nil {
		out["min_freq"] = dbus.MakeVariant(p.MinFreq.String())
	}
	if p.MaxFreq != nil {
		out["max_freq"] = dbus.MakeVariant(p.MaxFreq.String())
	}
	if p.MaxTemp != nil {
		out["max_temp"] = dbus.MakeVariant(p.MaxTemp.String())
	}
	return out
}

// parsePatch is patchDict's inverse; any unknown key or ill-typed value is
// an error.
func parsePatch(d map[string]dbus.Variant) (core.CPUPatch, error) {
	var p core.CPUPatch
	var errs []error
	for _, key := range slices.Sorted(maps.Keys(d)) {
		v := d[key]
		var err error
		switch key {
		case "governor":
			p.Governor, err = parseString(v, key, core.ParseGovernor)
		case "epp":
			p.EPP, err = parseString(v, key, core.ParseEPP)
		case "min_freq":
			p.MinFreq, err = parseString(v, key, core.ParseMinFreq)
		case "max_freq":
			p.MaxFreq, err = parseString(v, key, core.ParseMaxFreq)
		case "max_temp":
			p.MaxTemp, err = parseString(v, key, core.ParseMaxTemp)
		case "boost":
			b, ok := v.Value().(bool)
			if !ok {
				err = errors.New("boost must be a boolean")
			}
			p.Boost = &b
		default:
			err = fmt.Errorf("unknown key %q", key)
		}
		errs = append(errs, err)
	}
	return p, errors.Join(errs...)
}

func parseString[T any](v dbus.Variant, key string, parse func(string) (T, error)) (*T, error) {
	s, ok := v.Value().(string)
	if !ok {
		return nil, fmt.Errorf("%s must be a string", key)
	}
	t, err := parse(s)
	return &t, err
}

// dbusError maps engine and core errors to the contract's error names.
func dbusError(err error) *dbus.Error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, engine.ErrStaleRevision):
		return bus.Errorf(ErrStaleRevision, "%v", err)
	case errors.Is(err, engine.ErrInvalidConfig), errors.Is(err, core.ErrInvalid):
		return bus.Errorf(ErrInvalidConfig, "%v", err)
	case errors.Is(err, engine.ErrNotSaved):
		return bus.Errorf(ErrNotSaved, "%v", err)
	case errors.Is(err, engine.ErrNotApplied):
		return bus.Errorf(ErrNotApplied, "%v", err)
	default:
		return bus.Errorf(bus.ErrFailed, "%v", err)
	}
}

type methods struct{ a *API }

func (m methods) check(ctx context.Context, sender dbus.Sender, action string) *dbus.Error {
	return m.a.auth.Check(ctx, sender, actionPrefix+action)
}

// SetProfile makes a manual selection.
func (m methods) SetProfile(sender dbus.Sender, name string) *dbus.Error {
	ctx, cancel := bus.CallContext()
	defer cancel()
	if err := m.check(ctx, sender, "set-profile"); err != nil {
		return err
	}
	p, err := core.ParseProfile(name)
	if err != nil {
		return bus.Errorf(bus.ErrInvalidArgs, "%v", err)
	}
	caller := core.Caller{Interface: Iface, Client: bus.CallerName(ctx, m.a.conn, sender)}
	return dbusError(m.a.eng.SetProfile(ctx, p, caller))
}

// SetOverride sets temporary CPU settings.
func (m methods) SetOverride(sender dbus.Sender, settings map[string]dbus.Variant) *dbus.Error {
	ctx, cancel := bus.CallContext()
	defer cancel()
	if err := m.check(ctx, sender, "override"); err != nil {
		return err
	}
	p, err := parsePatch(settings)
	if err != nil {
		return bus.Errorf(bus.ErrInvalidArgs, "%s", strings.ReplaceAll(err.Error(), "\n", "; "))
	}
	return dbusError(m.a.eng.SetOverride(ctx, p))
}

// ClearOverride removes the override.
func (m methods) ClearOverride(sender dbus.Sender) *dbus.Error {
	ctx, cancel := bus.CallContext()
	defer cancel()
	if err := m.check(ctx, sender, "override"); err != nil {
		return err
	}
	return dbusError(m.a.eng.ClearOverride(ctx))
}

// GetConfig returns the config text and its revision. It needs no
// authorization: the file is world-readable anyway.
func (m methods) GetConfig() (string, string, *dbus.Error) {
	ctx, cancel := bus.CallContext()
	defer cancel()
	st, err := m.a.eng.Status(ctx)
	if err != nil {
		return "", "", dbusError(err)
	}
	return string(st.ConfigText), st.Revision, nil
}

// ReplaceConfig validates, saves and applies a new config.
func (m methods) ReplaceConfig(sender dbus.Sender, text, expected string) (string, *dbus.Error) {
	ctx, cancel := bus.CallContext()
	defer cancel()
	if err := m.check(ctx, sender, "configure"); err != nil {
		return "", err
	}
	rev, err := m.a.eng.ReplaceConfig(ctx, []byte(text), expected)
	return rev, dbusError(err)
}
