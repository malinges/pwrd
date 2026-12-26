// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"

	"github.com/godbus/dbus/v5"

	"github.com/malinges/pwrd/internal/api"
	"github.com/malinges/pwrd/internal/apiclient"
	"github.com/malinges/pwrd/internal/config"
	"github.com/malinges/pwrd/internal/dbusapi"
	"github.com/malinges/pwrd/internal/store"
)

// level is how a doctor check turned out.
type level int

const (
	levelOK level = iota
	// levelSkip: the check needs a running pwrd.
	levelSkip
	levelWarn
	levelFail
)

var levelNames = [...]string{"ok", "skip", "warn", "FAIL"}

func (l level) String() string { return levelNames[l] }

type finding struct {
	level level
	text  string
}

// unitState is what systemd reports about a unit.
type unitState struct {
	// LoadState, ActiveState and UnitFileState, as systemctl show names them.
	load, active, fileState string
	// result and status are the service's Result and ExecMainStatus.
	result string
	status int32
	err    error
}

// facts is everything doctor judges. gather collects them; diagnose judges
// them without I/O.
type facts struct {
	ppd, pwrd, notify unitState
	// powerprofilesctl: ppd's command-line client is installed.
	powerprofilesctl bool
	// owners maps pwrd's and ppd's bus names to their owners, "" for none.
	owners    map[string]string
	ownersErr error
	// version is pwrctl's build, api.Version.
	version string
	// props are pwrd's properties, nil when they can't be read.
	props    map[string]dbus.Variant
	propsErr error
	// config is the content of the config file at configPath, or the
	// error reading it.
	configPath string
	config     []byte
	configErr  error
}

const (
	ppdUnit    = "power-profiles-daemon.service"
	pwrdUnit   = "pwrd.service"
	notifyUnit = "pwrd-notify.service"
)

// diagnose judges the facts, in the order a fix should go: ppd out of the
// way, pwrd running, then what pwrd reports, then the config.
func diagnose(f facts) []finding {
	var out []finding
	add := func(l level, format string, args ...any) { out = append(out, finding{l, fmt.Sprintf(format, args...)}) }

	switch u := f.ppd; {
	case u.err != nil:
		add(levelFail, "%s: can't ask systemd: %v", ppdUnit, u.err)
	case u.load == "not-found":
		add(levelFail, "power-profiles-daemon isn't installed: pwrd needs its bus policy to serve ppd's names. Install it, then: sudo systemctl mask %s", ppdUnit)
	case u.load != "masked":
		add(levelFail, "%s isn't masked, so a client's call can start it, which stops pwrd: sudo systemctl mask --now %s", ppdUnit, ppdUnit)
	case u.active != "inactive":
		add(levelFail, "%s is masked but %s: sudo systemctl stop %s", ppdUnit, u.active, ppdUnit)
	default:
		add(levelOK, "%s is masked and stopped", ppdUnit)
	}
	if f.powerprofilesctl {
		add(levelOK, "powerprofilesctl is installed")
	} else {
		add(levelWarn, "powerprofilesctl isn't installed: game-performance and other tools call it; it comes with power-profiles-daemon")
	}

	switch u := f.pwrd; {
	case u.err != nil:
		add(levelFail, "%s: can't ask systemd: %v", pwrdUnit, u.err)
	case !enabled(u.fileState):
		add(levelFail, "%s is %s, not enabled: sudo systemctl enable --now %s", pwrdUnit, u.fileState, pwrdUnit)
	default:
		add(levelOK, "%s is enabled", pwrdUnit)
	}
	switch u := f.pwrd; {
	case u.err != nil:
	case u.active == "active":
		add(levelOK, "%s is running", pwrdUnit)
	case u.status == config.ExitInvalid:
		add(levelFail, "%s stopped on an invalid config; fix it (see below), then: sudo systemctl restart %s", pwrdUnit, pwrdUnit)
	default:
		add(levelFail, "%s is %s (result: %s); see journalctl -u pwrd", pwrdUnit, u.active, u.result)
	}

	switch u := f.notify; {
	case u.err != nil:
		add(levelWarn, "%s (user): can't ask systemd: %v", notifyUnit, u.err)
	case !enabled(u.fileState) || u.active != "active":
		add(levelWarn, "%s (user) is %s and %s, so refused chargers and degraded detection go unnoticed: systemctl --user enable --now %s", notifyUnit, u.fileState, u.active, notifyUnit)
	default:
		add(levelOK, "%s (user) is enabled and running", notifyUnit)
	}

	running := apiclient.Prop[string](f.props, "Version")
	switch {
	case f.props == nil:
		add(levelSkip, "bus names, charger detection and CPU control not checked: %v", f.propsErr)
	case running != f.version:
		if running == "" {
			running = "an older build"
		}
		add(levelWarn, "pwrd runs %s and pwrctl is %s; after an upgrade: sudo systemctl restart %s", running, f.version, pwrdUnit)
		add(levelSkip, "bus names, charger detection and CPU control not checked until pwrd and pwrctl are the same build")
	default:
		out = append(out, diagnosePwrd(f)...)
	}

	switch err := f.configErr; {
	case err != nil:
		add(levelFail, "%s can't be read: %v", f.configPath, err)
	default:
		if _, err := config.Parse(f.config); err != nil {
			add(levelFail, "%s is invalid: %v", f.configPath, err)
		} else if f.props == nil {
			add(levelOK, "%s is valid", f.configPath)
		} else if apiclient.Prop[string](f.props, "ConfigRevision") != config.Revision(f.config) {
			add(levelWarn, "%s was edited since pwrd loaded it, so pwrd runs the old one and refuses config changes: sudo systemctl restart %s", f.configPath, pwrdUnit)
		} else {
			add(levelOK, "%s is valid and loaded", f.configPath)
		}
	}
	return out
}

// enabled reports whether a UnitFileState starts the unit at boot or login;
// "enabled-runtime" does until the next reboot.
func enabled(fileState string) bool {
	return fileState == "enabled" || fileState == "enabled-runtime"
}

// diagnosePwrd judges what a running pwrd reports.
func diagnosePwrd(f facts) []finding {
	var out []finding
	add := func(l level, format string, args ...any) { out = append(out, finding{l, fmt.Sprintf(format, args...)}) }

	if f.ownersErr != nil {
		add(levelFail, "bus names: %v", f.ownersErr)
	} else {
		owner := f.owners[api.Name]
		ok := true
		for _, name := range []string{dbusapi.UPower, dbusapi.Hadess} {
			switch o := f.owners[name]; {
			case o == "":
				ok = false
				add(levelFail, "nobody owns %s, so ppd's clients can't reach pwrd; see journalctl -u pwrd", name)
			case o != owner:
				ok = false
				add(levelFail, "%s belongs to %s, not pwrd (%s)", name, o, owner)
			}
		}
		if ok {
			add(levelOK, "pwrd serves its bus name and power-profiles-daemon's")
		}
	}

	s := func(k string) string { return apiclient.Prop[string](f.props, k) }
	switch why, bad := apiclient.DetectionDegraded(f.props); {
	case bad:
		add(levelFail, "charger detection is degraded: %s", why)
	case s("PowerSourceDetection") == "ec":
		add(levelOK, "charger detection reads the embedded controller (model and DSDT match, ec_sys loaded)")
	default:
		add(levelWarn, "charger detection uses sysfs (%s): this isn't the Legion Pro 5 16ADR10, the one model pwrd reads the embedded controller of and knows the firmware rules of", s("PowerSourceDetectionReason"))
	}
	if why := s("CpuNotManaged"); why != "" {
		add(levelFail, "CPU settings aren't applied: %s; pwrd needs amd-pstate in active mode (amd_pstate=active on the kernel command line)", why)
	} else {
		add(levelOK, "pwrd applies the CPU settings")
	}
	if why := s("MaxTempNotManaged"); why != "" {
		add(levelFail, "max_temp isn't applied: %s; pwrd needs the ryzen_smu module, and a restart after installing it", why)
	}
	if e := s("LastError"); e != "" {
		add(levelWarn, "pwrd's last apply failed and is being retried: %s", e)
	}
	return out
}

// gather collects the facts: units from systemd over D-Bus, names from the
// bus, properties from pwrd, and the config file. user is the session bus,
// nil if there is none.
func (c client) gather(user *dbus.Conn, userErr error, configPath string) facts {
	ctx := context.Background()
	f := facts{
		ppd:        unit(ctx, c.conn, ppdUnit),
		pwrd:       unit(ctx, c.conn, pwrdUnit),
		version:    api.Version,
		configPath: configPath,
	}
	if user != nil {
		f.notify = unit(ctx, user, notifyUnit)
	} else {
		f.notify.err = userErr
	}
	_, err := exec.LookPath("powerprofilesctl")
	f.powerprofilesctl = err == nil
	f.owners, f.ownersErr = owners(ctx, c.conn, api.Name, dbusapi.UPower, dbusapi.Hadess)
	f.props, f.propsErr = c.pwrd.Props(ctx)
	f.config, f.configErr = os.ReadFile(f.configPath)
	return f
}

// unit asks systemd on conn about a unit. LoadUnit reports a unit that
// doesn't exist as "not-found" rather than failing.
func unit(ctx context.Context, conn *dbus.Conn, name string) unitState {
	var path dbus.ObjectPath
	sd := conn.Object("org.freedesktop.systemd1", "/org/freedesktop/systemd1")
	if err := apiclient.Call(ctx, sd, "org.freedesktop.systemd1.Manager.LoadUnit", name).Store(&path); err != nil {
		return unitState{err: err}
	}
	obj := conn.Object("org.freedesktop.systemd1", path)
	var u unitState
	var errs []error
	get := func(iface, prop string, into any) {
		var v dbus.Variant
		err := apiclient.Call(ctx, obj, "org.freedesktop.DBus.Properties.Get", iface, prop).Store(&v)
		if err == nil {
			err = v.Store(into)
		}
		errs = append(errs, err)
	}
	get("org.freedesktop.systemd1.Unit", "LoadState", &u.load)
	get("org.freedesktop.systemd1.Unit", "ActiveState", &u.active)
	get("org.freedesktop.systemd1.Unit", "UnitFileState", &u.fileState)
	get("org.freedesktop.systemd1.Service", "Result", &u.result)
	get("org.freedesktop.systemd1.Service", "ExecMainStatus", &u.status)
	u.err = errors.Join(errs...)
	return u
}

// owners returns the owner of each name, "" for a name nobody owns.
func owners(ctx context.Context, conn *dbus.Conn, names ...string) (map[string]string, error) {
	out := map[string]string{}
	for _, name := range names {
		var owner string
		err := apiclient.Call(ctx, conn.BusObject(), "org.freedesktop.DBus.GetNameOwner", name).Store(&owner)
		if apiclient.NoOwner(err) {
			err = nil
		}
		if err != nil {
			return nil, fmt.Errorf("owner of %s: %w", name, err)
		}
		out[name] = owner
	}
	return out, nil
}

// errProblems: doctor found something to fix.
var errProblems = errors.New("problems found")

// doctor checks the setup pwrd needs and prints one line per check. It
// fails if any check does.
func (c client) doctor() error {
	user, userErr := dbus.ConnectSessionBus()
	if userErr == nil {
		defer user.Close()
	}
	failed := 0
	for _, f := range diagnose(c.gather(user, userErr, store.DefaultConfigPath)) {
		fmt.Fprintf(c.stdout, "%-4s  %s\n", f.level, f.text)
		if f.level == levelFail {
			failed++
		}
	}
	if failed > 0 {
		return fmt.Errorf("%w: %d", errProblems, failed)
	}
	return nil
}
