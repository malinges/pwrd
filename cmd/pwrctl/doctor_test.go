// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/godbus/dbus/v5"

	"github.com/malinges/pwrd/internal/api"
	"github.com/malinges/pwrd/internal/config"
	"github.com/malinges/pwrd/internal/dbusapi"
	"github.com/malinges/pwrd/internal/engine/enginetest"
)

func shippedConfig(t *testing.T) []byte {
	t.Helper()
	text, err := os.ReadFile("../../dist/pwrd.toml")
	if err != nil {
		t.Fatal(err)
	}
	return text
}

// healthy is a set-up system: every check passes.
func healthy(t *testing.T) facts {
	text := shippedConfig(t)
	return facts{
		ppd:              unitState{load: "masked", active: "inactive", fileState: "masked"},
		pwrd:             unitState{load: "loaded", active: "active", fileState: "enabled", result: "success"},
		notify:           unitState{load: "loaded", active: "active", fileState: "enabled", result: "success"},
		powerprofilesctl: true,
		owners:           map[string]string{api.Name: ":1.5", dbusapi.UPower: ":1.5", dbusapi.Hadess: ":1.5"},
		version:          "v0.0.0-20261224000000-abcdef123456",
		props: map[string]dbus.Variant{
			"Version":                    dbus.MakeVariant("v0.0.0-20261224000000-abcdef123456"),
			"PowerSourceDetection":       dbus.MakeVariant("ec"),
			"PowerSourceDetectionReason": dbus.MakeVariant("ok"),
			"CpuNotManaged":              dbus.MakeVariant(""),
			"MaxTempNotManaged":          dbus.MakeVariant(""),
			"LastError":                  dbus.MakeVariant(""),
			"ConfigRevision":             dbus.MakeVariant(config.Revision(text)),
		},
		configPath: "/etc/pwrd/pwrd.toml",
		config:     text,
	}
}

// problems renders the findings that aren't ok as "level: text".
func problems(fs []finding) []string {
	var out []string
	for _, f := range fs {
		if f.level != levelOK {
			out = append(out, fmt.Sprintf("%s: %s", f.level, f.text))
		}
	}
	return out
}

func TestDiagnoseHealthy(t *testing.T) {
	if got := problems(diagnose(healthy(t))); len(got) != 0 {
		t.Errorf("problems on a healthy system:\n%s", strings.Join(got, "\n"))
	}
}

// Each broken fact gives exactly the findings listed, each one starting with
// its level and containing the text.
func TestDiagnose(t *testing.T) {
	down := func(f *facts) {
		f.pwrd.active, f.pwrd.result, f.pwrd.status = "failed", "exit-code", 1
		f.props, f.propsErr = nil, errors.New("no owner")
		f.owners = map[string]string{}
	}
	for _, tc := range []struct {
		name   string
		mutate func(*facts)
		want   []string
	}{
		{"ppd not masked", func(f *facts) { f.ppd.load, f.ppd.fileState = "loaded", "disabled" },
			[]string{"FAIL: power-profiles-daemon.service isn't masked"}},
		{"ppd masked but running", func(f *facts) { f.ppd.active = "active" },
			[]string{"FAIL: power-profiles-daemon.service is masked but active"}},
		{"ppd not installed", func(f *facts) { f.ppd.load = "not-found"; f.powerprofilesctl = false },
			[]string{"FAIL: power-profiles-daemon isn't installed", "warn: powerprofilesctl isn't installed"}},
		{"systemd unreachable", func(f *facts) { f.ppd.err = errors.New("no systemd") },
			[]string{"FAIL: power-profiles-daemon.service: can't ask systemd: no systemd"}},
		{"enabled until reboot", func(f *facts) { f.pwrd.fileState, f.notify.fileState = "enabled-runtime", "enabled-runtime" }, nil},
		{"pwrd disabled", func(f *facts) { f.pwrd.fileState = "disabled" },
			[]string{"FAIL: pwrd.service is disabled, not enabled"}},
		{"pwrd down", down, []string{"FAIL: pwrd.service is failed (result: exit-code); see journalctl -u pwrd",
			"skip: bus names, charger detection and CPU control not checked: no owner"}},
		{"pwrd stopped on its config", func(f *facts) {
			down(f)
			f.pwrd.status = config.ExitInvalid
			f.config = []byte("version = 1\n")
		}, []string{"FAIL: pwrd.service stopped on an invalid config", "skip: bus names",
			"FAIL: /etc/pwrd/pwrd.toml is invalid"}},
		{"no config file", func(f *facts) { f.config, f.configErr = nil, os.ErrNotExist },
			[]string{"FAIL: /etc/pwrd/pwrd.toml can't be read: file does not exist"}},
		{"config edited by hand", func(f *facts) { f.config = append(f.config, "\n# edited\n"...) },
			[]string{"warn: /etc/pwrd/pwrd.toml was edited since pwrd loaded it"}},
		{"notifier off", func(f *facts) { f.notify.fileState, f.notify.active = "disabled", "inactive" },
			[]string{"warn: pwrd-notify.service (user) is disabled and inactive"}},
		{"no session bus", func(f *facts) { f.notify = unitState{err: errors.New("no session")} },
			[]string{"warn: pwrd-notify.service (user): can't ask systemd: no session"}},
		{"ppd names taken", func(f *facts) { f.owners[dbusapi.UPower] = ":1.9"; delete(f.owners, dbusapi.Hadess) },
			[]string{"FAIL: org.freedesktop.UPower.PowerProfiles belongs to :1.9, not pwrd (:1.5)",
				"FAIL: nobody owns net.hadess.PowerProfiles"}},
		{"BIOS update", func(f *facts) {
			f.props["PowerSourceDetection"], f.props["PowerSourceDetectionReason"] = dbus.MakeVariant("fallback"), dbus.MakeVariant("dsdt-changed")
		}, []string{"FAIL: charger detection is degraded: The BIOS changed"}},
		{"another model", func(f *facts) {
			f.props["PowerSourceDetection"], f.props["PowerSourceDetectionReason"] = dbus.MakeVariant("fallback"), dbus.MakeVariant("dmi-mismatch")
		}, []string{"warn: charger detection uses sysfs (dmi-mismatch): this isn't the Legion Pro 5 16ADR10"}},
		{"amd-pstate passive", func(f *facts) { f.props["CpuNotManaged"] = dbus.MakeVariant(`amd-pstate status is "passive"`) },
			[]string{`FAIL: CPU settings aren't applied: amd-pstate status is "passive"; pwrd needs amd-pstate in active mode`}},
		{"max_temp without ryzen_smu", func(f *facts) { f.props["MaxTempNotManaged"] = dbus.MakeVariant("ryzen_smu isn't loaded") },
			[]string{"FAIL: max_temp isn't applied: ryzen_smu isn't loaded; pwrd needs the ryzen_smu module"}},
		{"pwrd not restarted after an upgrade", func(f *facts) { f.version = "v0.0.0-20261225000000-123456abcdef" },
			[]string{"warn: pwrd runs v0.0.0-20261224000000-abcdef123456 and pwrctl is v0.0.0-20261225000000-123456abcdef",
				"skip: bus names, charger detection and CPU control not checked until"}},
		{"pwrd older than the Version property", func(f *facts) { delete(f.props, "Version"); delete(f.props, "CpuNotManaged") },
			[]string{"warn: pwrd runs an older build and pwrctl is", "skip: bus names"}},
		{"retrying", func(f *facts) { f.props["LastError"] = dbus.MakeVariant("write: EIO") },
			[]string{"warn: pwrd's last apply failed and is being retried: write: EIO"}},
	} {
		f := healthy(t)
		tc.mutate(&f)
		got := problems(diagnose(f))
		if len(got) != len(tc.want) || slices.ContainsFunc(tc.want, func(w string) bool {
			return !slices.ContainsFunc(got, func(g string) bool { return strings.HasPrefix(g, w) })
		}) {
			t.Errorf("%s:\n%s\nwant prefixes:\n%s", tc.name, strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
		}
	}
}

// gather reads pwrd, the bus and the config file; the test bus has no
// systemd and no ppd names.
func TestGather(t *testing.T) {
	c, _, _ := setup(t, "")
	path := filepath.Join(t.TempDir(), "pwrd.toml")
	if err := os.WriteFile(path, []byte(enginetest.ConfigText), 0o644); err != nil {
		t.Fatal(err)
	}
	f := c.gather(nil, errors.New("no session"), path)
	if f.ppd.err == nil || f.pwrd.err == nil || f.notify.err == nil {
		t.Errorf("units read without systemd: %+v %+v %+v", f.ppd, f.pwrd, f.notify)
	}
	if f.ownersErr != nil || f.owners[api.Name] == "" || f.owners[dbusapi.UPower] != "" {
		t.Errorf("owners = %v, %v", f.owners, f.ownersErr)
	}
	if f.props == nil || f.configErr != nil {
		t.Fatalf("props %v (%v), config error %v", f.props, f.propsErr, f.configErr)
	}
	if v := f.props["Version"].Value(); f.version != api.Version || v != api.Version {
		t.Errorf("version %q, pwrd's %v, want %q", f.version, v, api.Version)
	}
	got := strings.Join(problems(diagnose(f)), "\n")
	for _, want := range []string{"nobody owns " + dbusapi.UPower} {
		if !strings.Contains(got, want) {
			t.Errorf("problems lack %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "pwrd.toml") {
		t.Errorf("the config pwrd runs reported as a problem:\n%s", got)
	}
}

// fakeManager is systemd's manager: it knows one unit.
type fakeManager struct{}

const fakeUnitPath = dbus.ObjectPath("/org/freedesktop/systemd1/unit/pwrd_2eservice")

func (fakeManager) LoadUnit(name string) (dbus.ObjectPath, *dbus.Error) {
	if name != pwrdUnit {
		return "", dbus.MakeFailedError(errors.New("no such unit"))
	}
	return fakeUnitPath, nil
}

// fakeUnit serves a unit's properties, by interface.
type fakeUnit map[string]map[string]dbus.Variant

func (u fakeUnit) Get(iface, prop string) (dbus.Variant, *dbus.Error) {
	v, ok := u[iface][prop]
	if !ok {
		return dbus.Variant{}, dbus.NewError("org.freedesktop.DBus.Error.UnknownProperty", nil)
	}
	return v, nil
}

// unit reads systemd's typed properties over the bus.
func TestUnit(t *testing.T) {
	c, _, _ := setup(t, "")
	props := fakeUnit{
		"org.freedesktop.systemd1.Unit": {"LoadState": dbus.MakeVariant("loaded"),
			"ActiveState": dbus.MakeVariant("failed"), "UnitFileState": dbus.MakeVariant("enabled")},
		"org.freedesktop.systemd1.Service": {"Result": dbus.MakeVariant("exit-code"),
			"ExecMainStatus": dbus.MakeVariant(int32(config.ExitInvalid))},
	}
	if err := c.conn.Export(fakeManager{}, "/org/freedesktop/systemd1", "org.freedesktop.systemd1.Manager"); err != nil {
		t.Fatal(err)
	}
	if err := c.conn.Export(props, fakeUnitPath, "org.freedesktop.DBus.Properties"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.conn.RequestName("org.freedesktop.systemd1", dbus.NameFlagDoNotQueue); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	want := unitState{load: "loaded", active: "failed", fileState: "enabled", result: "exit-code", status: config.ExitInvalid}
	if got := unit(ctx, c.conn, pwrdUnit); got != want {
		t.Errorf("unit = %+v, want %+v", got, want)
	}
	if got := unit(ctx, c.conn, ppdUnit); got.err == nil {
		t.Errorf("unknown unit: %+v", got)
	}
	delete(props["org.freedesktop.systemd1.Service"], "Result")
	if got := unit(ctx, c.conn, pwrdUnit); got.err == nil || got.active != "failed" {
		t.Errorf("missing property: %+v", got)
	}
}
