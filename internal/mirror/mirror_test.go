// SPDX-License-Identifier: GPL-3.0-or-later

package mirror

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/malinges/pwrd/internal/bus"
	"github.com/malinges/pwrd/internal/bus/bustest"
	"github.com/malinges/pwrd/internal/core"
	"github.com/malinges/pwrd/internal/dbusapi/dbusapitest"
	"github.com/malinges/pwrd/internal/engine/enginetest"
)

type env struct {
	t      *testing.T
	addr   string
	polkit *bustest.Polkit
	rig    *enginetest.Rig
	client *dbus.Conn
}

// setup runs the engine on fakes, the mirror on a private bus with a mock
// polkit, and connects a client.
func setup(t *testing.T, p core.Profile, src core.Source) *env {
	t.Helper()
	addr := bustest.Start(t)
	e := &env{t: t, addr: addr, polkit: bustest.StartPolkit(t, addr), rig: enginetest.New(t, p, src, core.Memory{})}
	e.rig.Start()
	server := bustest.Connect(t, addr)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	m, err := Export(server, e.rig.Engine, bus.Polkit{Conn: server}, log)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- m.Run(ctx, e.rig.Feed) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	for _, name := range []string{Name, LegacyName} {
		if reply, err := server.RequestName(name, dbus.NameFlagDoNotQueue); err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
			t.Fatalf("own %s: %v %v", name, reply, err)
		}
	}
	e.client = bustest.Connect(t, addr)
	return e
}

func (e *env) obj(legacy bool) dbus.BusObject {
	if legacy {
		return e.client.Object(LegacyName, LegacyPath)
	}
	return e.client.Object(Name, Path)
}

func ifaceOf(legacy bool) string {
	if legacy {
		return LegacyName
	}
	return Name
}

func (e *env) get(name string) any {
	e.t.Helper()
	return e.getOn(false, name)
}

func (e *env) getOn(legacy bool, name string) any {
	e.t.Helper()
	v, err := e.obj(legacy).GetProperty(ifaceOf(legacy) + "." + name)
	if err != nil {
		e.t.Fatalf("Get %s: %v", name, err)
	}
	return v.Value()
}

func (e *env) set(name string, v any) error {
	return e.obj(false).SetProperty(Name+"."+name, dbus.MakeVariant(v))
}

func (e *env) hold(profile string) (uint32, error) {
	var cookie uint32
	err := e.obj(false).Call(Name+".HoldProfile", 0, profile, "testReason", "testApplication").Store(&cookie)
	return cookie, err
}

func (e *env) release(c uint32) error {
	return e.obj(false).Call(Name+".ReleaseProfile", 0, c).Err
}

func errName(err error) string {
	var de dbus.Error
	if errors.As(err, &de) {
		return de.Name
	}
	return ""
}

func wantErr(t *testing.T, err error, name string) {
	t.Helper()
	if got := errName(err); got != name {
		t.Fatalf("error %v (%q), want %s", err, got, name)
	}
}

// eventually polls cond for up to 5 s.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func profileNames(v any) []string {
	var out []string
	for _, p := range v.([]map[string]dbus.Variant) {
		out = append(out, p["Profile"].Value().(string))
	}
	return out
}

func TestIntrospection(t *testing.T) {
	e := setup(t, core.Balanced, core.SlimTip)
	for _, legacy := range []bool{false, true} {
		dbusapitest.CheckServed(t, e.obj(legacy), ifaceOf(legacy))
	}
}

// Losing the bus ends Run with an error, so that the daemon exits and is
// restarted.
func TestBusLost(t *testing.T) {
	addr := bustest.Start(t)
	rig := enginetest.New(t, core.Balanced, core.SlimTip, core.Memory{})
	rig.Start()
	server := bustest.Connect(t, addr)
	m, err := Export(server, rig.Engine, bus.Polkit{Conn: server}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- m.Run(t.Context(), rig.Feed) }()
	server.Close()
	select {
	case err := <-done:
		if err == nil {
			t.Error("Run returned no error")
		}
	case <-time.After(5 * time.Second):
		t.Error("Run still waiting")
	}
}

func TestUnknownInterface(t *testing.T) {
	e := setup(t, core.Balanced, core.SlimTip)
	wantErr(t, e.obj(false).Call("org.example.Nope.Method", 0).Err, bus.ErrUnknownIface) // D6
}

func TestUnknownMethod(t *testing.T) {
	e := setup(t, core.Balanced, core.SlimTip)
	wantErr(t, e.obj(false).Call(Name+".Nope", 0).Err, bus.ErrUnknownMethod)
}

func TestActiveProfile(t *testing.T) {
	e := setup(t, core.Custom, core.SlimTip)
	if got := e.get("ActiveProfile"); got != "performance" {
		t.Errorf("custom: ActiveProfile = %v (D1)", got)
	}
	e.rig.Profile.Set(core.LowPower) // Fn+Q
	eventually(t, "power-saver", func() bool { return e.get("ActiveProfile") == "power-saver" })
}

func TestActiveProfileIsRunning(t *testing.T) {
	e := setup(t, core.Performance, core.Battery)
	if got := e.get("ActiveProfile"); got != "balanced" {
		t.Errorf("performance selected on battery: ActiveProfile = %v, want the running balanced (D2)", got)
	}
}

func TestConstantProperties(t *testing.T) {
	e := setup(t, core.Balanced, core.SlimTip)
	for _, legacy := range []bool{false, true} {
		for name, want := range map[string]any{
			"PerformanceInhibited": "", "PerformanceDegraded": "", "Version": "0.30", "Actions": []string{},
		} {
			if got := e.getOn(legacy, name); !reflect.DeepEqual(got, want) {
				t.Errorf("%s.%s = %#v, want %#v", ifaceOf(legacy), name, got, want)
			}
		}
	}
	if got := e.get("ActionsInfo"); len(got.([]map[string]dbus.Variant)) != 0 {
		t.Errorf("ActionsInfo = %v", got)
	}
}

func TestProfiles(t *testing.T) {
	e := setup(t, core.Balanced, core.SlimTip)
	profiles := e.get("Profiles").([]map[string]dbus.Variant)
	if got := profileNames(profiles); !slices.Equal(got, []string{"power-saver", "balanced", "performance"}) {
		t.Errorf("Profiles = %v", got)
	}
	for k, want := range map[string]string{"CpuDriver": "amd_pstate", "PlatformDriver": "platform_profile", "Driver": "multiple"} {
		if got := profiles[0][k].Value(); got != want {
			t.Errorf("%s = %v, want %s", k, got, want)
		}
	}
}

func TestProfilesOnRestrictedSource(t *testing.T) {
	e := setup(t, core.Balanced, core.USBC)
	if got := profileNames(e.get("Profiles")); !slices.Equal(got, []string{"power-saver", "balanced"}) {
		t.Errorf("Profiles on USB-C = %v (D2)", got)
	}
}

func TestPropertiesChangedBothObjects(t *testing.T) {
	e := setup(t, core.Balanced, core.SlimTip)
	sigs := bustest.Signals(t, e.client)
	if err := e.set("ActiveProfile", "power-saver"); err != nil {
		t.Fatal(err)
	}
	seen := map[dbus.ObjectPath]bool{}
	timeout := time.After(5 * time.Second)
	for len(seen) < 2 {
		select {
		case s := <-sigs:
			if s.Name != "org.freedesktop.DBus.Properties.PropertiesChanged" {
				continue
			}
			iface := s.Body[0].(string)
			changed := s.Body[1].(map[string]dbus.Variant)
			if (s.Path == Path && iface != Name) || (s.Path == LegacyPath && iface != LegacyName) {
				t.Errorf("%s sent PropertiesChanged for %s", s.Path, iface)
			}
			if v, ok := changed["ActiveProfile"]; ok && v.Value() == "power-saver" {
				seen[s.Path] = true
			}
			if inv := s.Body[2].([]string); len(inv) != 0 {
				t.Errorf("invalidated %v", inv)
			}
		case <-timeout:
			t.Fatalf("PropertiesChanged seen on %v only", seen)
		}
	}
}

func TestInvalidProperty(t *testing.T) {
	e := setup(t, core.Balanced, core.SlimTip)
	_, err := e.obj(false).GetProperty(Name + ".Foothebar")
	wantErr(t, err, bus.ErrInvalidArgs)
	wantErr(t, e.set("Foothebar", "x"), bus.ErrInvalidArgs)
	wantErr(t, e.set("Version", "1.0"), bus.ErrInvalidArgs)
	if err := e.obj(true).SetProperty(LegacyName+".BatteryAware", dbus.MakeVariant(false)); errName(err) != bus.ErrInvalidArgs {
		t.Errorf("legacy BatteryAware: %v", err)
	}
}

func TestNotAllowedProfile(t *testing.T) {
	e := setup(t, core.Balanced, core.SlimTip)
	e.polkit.Allow()
	wantErr(t, e.set("ActiveProfile", "power-saver"), bus.ErrAccessDenied)
	if got := e.get("ActiveProfile"); got != "balanced" {
		t.Errorf("ActiveProfile = %v", got)
	}
	if checks := e.polkit.Checks(); !slices.Contains(checks, actionPrefix+"switch-profile") {
		t.Errorf("polkit checks %v", checks)
	}
}

func TestSetInvalidProfile(t *testing.T) {
	e := setup(t, core.Balanced, core.SlimTip)
	wantErr(t, e.set("ActiveProfile", "turbo"), bus.ErrFailed)
	wantErr(t, e.set("ActiveProfile", "custom"), bus.ErrFailed)
	wantErr(t, e.set("ActiveProfile", int32(3)), bus.ErrInvalidArgs)
}

func TestSetUnavailableProfile(t *testing.T) {
	e := setup(t, core.Balanced, core.Battery)
	wantErr(t, e.set("ActiveProfile", "performance"), bus.ErrFailed)
}

func TestSetRecordsCaller(t *testing.T) {
	e := setup(t, core.Balanced, core.SlimTip)
	if err := e.set("ActiveProfile", "power-saver"); err != nil {
		t.Fatal(err)
	}
	c := e.rig.Status().SelectionCause
	if c.Kind != core.CauseCall || c.Caller.Interface != Name ||
		!strings.HasSuffix(c.Caller.Client, fmt.Sprintf("[%d]", os.Getpid())) {
		t.Errorf("SelectionCause = %+v, want a call from this process on %s", c, Name)
	}
}

func TestSetSameProfileKeepsHolds(t *testing.T) {
	e := setup(t, core.Balanced, core.SlimTip)
	if _, err := e.hold("performance"); err != nil {
		t.Fatal(err)
	}
	if err := e.set("ActiveProfile", "performance"); err != nil {
		t.Fatal(err)
	}
	if holds := e.get("ActiveProfileHolds").([]map[string]dbus.Variant); len(holds) != 1 {
		t.Errorf("holds = %v (C23)", holds)
	}
	if c := e.rig.Status().SelectionCause; c.Kind != core.CauseStartup {
		t.Errorf("SelectionCause = %+v after setting the current profile", c)
	}
}

// Setting the name ActiveProfile reports does nothing, even when the profile
// behind it is another one.
func TestSetReportedProfile(t *testing.T) {
	for _, tt := range []struct {
		selected core.Profile
		source   core.Source
	}{{core.Custom, core.SlimTip}, {core.MaxPower, core.SlimTip}, {core.Performance, core.Battery}} {
		e := setup(t, tt.selected, tt.source)
		if err := e.set("ActiveProfile", e.get("ActiveProfile")); err != nil {
			t.Fatal(err)
		}
		if st := e.rig.Status(); st.Selected != tt.selected || st.SelectionCause.Kind != core.CauseStartup {
			t.Errorf("%s on %s: selected %s, cause %+v", tt.selected, tt.source, st.Selected, st.SelectionCause)
		}
	}
}

// While a write fails, ActiveProfile still reports the old profile, and
// setting it takes the change back.
func TestSetReportedProfileWhileWriteFails(t *testing.T) {
	e := setup(t, core.Balanced, core.SlimTip)
	e.rig.Writer.SetErr(errors.New("EIO"))
	wantErr(t, e.set("ActiveProfile", "performance"), bus.ErrFailed)
	if err := e.set("ActiveProfile", "balanced"); err != nil {
		t.Fatal(err)
	}
	if st := e.rig.Status(); st.Selected != core.Balanced {
		t.Errorf("selected %s, want balanced", st.Selected)
	}
}

func TestSetReleasesHolds(t *testing.T) {
	e := setup(t, core.Balanced, core.SlimTip)
	sigs := bustest.Signals(t, e.client)
	cookie, err := e.hold("performance")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.set("ActiveProfile", "balanced"); err != nil {
		t.Fatal(err)
	}
	if holds := e.get("ActiveProfileHolds").([]map[string]dbus.Variant); len(holds) != 0 {
		t.Errorf("holds = %v", holds)
	}
	waitReleased(t, sigs, cookie, Path)
}

func waitReleased(t *testing.T, sigs chan *dbus.Signal, cookie uint32, path dbus.ObjectPath) {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case s := <-sigs:
			if s.Name == ifaceForPath(path)+".ProfileReleased" {
				if s.Path != path || s.Body[0].(uint32) != cookie {
					t.Fatalf("ProfileReleased %v on %s, want %d on %s", s.Body, s.Path, cookie, path)
				}
				return
			}
		case <-timeout:
			t.Fatalf("no ProfileReleased(%d)", cookie)
		}
	}
}

func ifaceForPath(p dbus.ObjectPath) string {
	if p == LegacyPath {
		return LegacyName
	}
	return Name
}

func TestHoldRelease(t *testing.T) {
	e := setup(t, core.Balanced, core.SlimTip)
	sigs := bustest.Signals(t, e.client)
	cookie, err := e.hold("performance")
	if err != nil || cookie == 0 {
		t.Fatalf("HoldProfile = %d, %v", cookie, err)
	}
	if got := e.get("ActiveProfile"); got != "performance" {
		t.Errorf("ActiveProfile = %v", got)
	}
	holds := e.get("ActiveProfileHolds").([]map[string]dbus.Variant)
	want := map[string]dbus.Variant{
		"ApplicationId": dbus.MakeVariant("testApplication"),
		"Profile":       dbus.MakeVariant("performance"),
		"Reason":        dbus.MakeVariant("testReason"),
	}
	if len(holds) != 1 || !reflect.DeepEqual(holds[0], want) {
		t.Errorf("ActiveProfileHolds = %v", holds)
	}
	if err := e.release(cookie); err != nil {
		t.Fatal(err)
	}
	waitReleased(t, sigs, cookie, Path)
	if got := e.get("ActiveProfile"); got != "balanced" {
		t.Errorf("after release: %v (C37)", got)
	}

	// From power-saver, a hold and its release come back to power-saver.
	if err := e.set("ActiveProfile", "power-saver"); err != nil {
		t.Fatal(err)
	}
	cookie, _ = e.hold("performance")
	if got := e.get("ActiveProfile"); got != "performance" {
		t.Errorf("held: %v", got)
	}
	e.release(cookie)
	if got := e.get("ActiveProfile"); got != "power-saver" {
		t.Errorf("released: %v", got)
	}
}

func TestLegacyHoldSignalsOnLegacyObject(t *testing.T) {
	e := setup(t, core.Balanced, core.SlimTip)
	sigs := bustest.Signals(t, e.client)
	var cookie uint32
	if err := e.obj(true).Call(LegacyName+".HoldProfile", 0, "power-saver", "", "").Store(&cookie); err != nil {
		t.Fatal(err)
	}
	if err := e.obj(true).Call(LegacyName+".ReleaseProfile", 0, cookie).Err; err != nil {
		t.Fatal(err)
	}
	waitReleased(t, sigs, cookie, LegacyPath)
}

func TestHoldPriority(t *testing.T) {
	e := setup(t, core.Balanced, core.SlimTip)
	for _, order := range [][4]string{
		{"performance", "power-saver", "performance", "power-saver"},
		{"performance", "power-saver", "power-saver", "performance"},
		{"power-saver", "performance", "power-saver", "performance"},
		{"power-saver", "performance", "performance", "power-saver"},
	} {
		cookies := map[string]uint32{}
		cookies[order[0]], _ = e.hold(order[0])
		cookies[order[1]], _ = e.hold(order[1])
		if got := e.get("ActiveProfile"); got != "power-saver" {
			t.Errorf("%v: both held: %v", order, got)
		}
		e.release(cookies[order[2]])
		if got, want := e.get("ActiveProfile"), order[3]; got != want {
			t.Errorf("%v: after first release: %v, want %s", order, got, want)
		}
		e.release(cookies[order[3]])
		if got := e.get("ActiveProfile"); got != "balanced" {
			t.Errorf("%v: after both: %v", order, got)
		}
	}
}

func TestNotAllowedHold(t *testing.T) {
	e := setup(t, core.Balanced, core.SlimTip)
	e.polkit.Allow()
	_, err := e.hold("performance")
	wantErr(t, err, bus.ErrAccessDenied)
	if holds := e.get("ActiveProfileHolds").([]map[string]dbus.Variant); len(holds) != 0 {
		t.Errorf("holds = %v", holds)
	}
}

func TestHoldInvalidProfile(t *testing.T) {
	e := setup(t, core.Balanced, core.SlimTip)
	_, err := e.hold("balanced")
	wantErr(t, err, bus.ErrInvalidArgs)
}

func TestHoldUnavailable(t *testing.T) {
	e := setup(t, core.Balanced, core.Battery)
	_, err := e.hold("performance")
	wantErr(t, err, bus.ErrInvalidArgs)
}

func TestReleaseUnknown(t *testing.T) {
	e := setup(t, core.Balanced, core.SlimTip)
	wantErr(t, e.release(4242), bus.ErrInvalidArgs)
}

func TestVanishingHold(t *testing.T) {
	e := setup(t, core.Balanced, core.SlimTip)
	holder := bustest.Connect(t, e.addr)
	var cookie uint32
	if err := holder.Object(Name, Path).Call(Name+".HoldProfile", 0, "performance", "", "").Store(&cookie); err != nil {
		t.Fatal(err)
	}
	if got := e.get("ActiveProfile"); got != "performance" {
		t.Fatalf("held: %v", got)
	}
	holder.Close()
	eventually(t, "hold released", func() bool { return e.get("ActiveProfile") == "balanced" })
}

func TestBatteryAware(t *testing.T) {
	e := setup(t, core.Balanced, core.SlimTip)
	if got := e.get("BatteryAware"); got != true {
		t.Errorf("BatteryAware = %v", got)
	}
	wantErr(t, e.set("BatteryAware", true), bus.ErrFailed) // C41
	if err := e.set("BatteryAware", false); err != nil {
		t.Fatal(err)
	}
	if got := e.get("BatteryAware"); got != false {
		t.Errorf("BatteryAware = %v", got)
	}
	e.polkit.Allow()
	wantErr(t, e.set("BatteryAware", true), bus.ErrAccessDenied)
}

func TestBatteryAwareReleasesHolds(t *testing.T) {
	e := setup(t, core.Balanced, core.SlimTip)
	if _, err := e.hold("performance"); err != nil {
		t.Fatal(err)
	}
	if err := e.set("BatteryAware", false); err != nil {
		t.Fatal(err)
	}
	if holds := e.get("ActiveProfileHolds").([]map[string]dbus.Variant); len(holds) != 0 {
		t.Errorf("holds = %v (C42)", holds)
	}
}

func TestSetActionEnabledLegacy(t *testing.T) {
	e := setup(t, core.Balanced, core.SlimTip)
	wantErr(t, e.obj(true).Call(LegacyName+".SetActionEnabled", 0, "trickle_charge", true).Err, bus.ErrUnknownMethod)
}

func TestSetActionEnabledUnknown(t *testing.T) {
	e := setup(t, core.Balanced, core.SlimTip)
	wantErr(t, e.obj(false).Call(Name+".SetActionEnabled", 0, "trickle_charge", true).Err, bus.ErrInvalidArgs)
	e.polkit.Allow()
	wantErr(t, e.obj(false).Call(Name+".SetActionEnabled", 0, "trickle_charge", true).Err, bus.ErrAccessDenied)
}
