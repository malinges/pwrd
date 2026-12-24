// SPDX-License-Identifier: GPL-3.0-or-later

// Package power reads the power source. On the one model it has been decoded
// for, it reads the embedded controller's adapter fields through ec_sys; it
// falls back to sysfs power_supply otherwise. Model-specific offsets never
// leave this package.
package power

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/malinges/pwrd/internal/core"
	"github.com/malinges/pwrd/internal/engine"
	"github.com/malinges/pwrd/internal/uevent"
)

// The decoded model: Lenovo Legion Pro 5 16ADR10. The EC map is the DSDT's
// ERAX region; a BIOS update could move it, hence the DSDT hash.
var legionPro5 = model{
	product: "83LT",
	dsdt:    "f9822d4f48fe3e6923bd3f4bcefe61c8333ee22e6f43a48316f7744a242f6225",
}

type model struct{ product, dsdt string }

const (
	offAPTS  = 0x3E // APTS bits 0-3 (adapter type, WMI), PDTT bit 6
	offWatts = 0x50 // adapter rated wattage
	offAdapt = 0xA3 // ACMO bit 3, ADPI bits 4-5, ADPT bit 7
	offDGDF  = 0xBA // dGPU power-limit level

	aptsRefused = 3
)

const (
	ecIO        = "sys/kernel/debug/ec/ec0/io"
	debugfs     = "sys/kernel/debug"
	lockdown    = "sys/kernel/security/lockdown"
	dmiProduct  = "sys/class/dmi/id/product_name"
	dsdt        = "sys/firmware/acpi/tables/DSDT"
	mainsOnline = "sys/class/power_supply/ADP0/online"
	ucsiOnline  = "sys/class/power_supply/ucsi-source-psy-*/online"
)

// Source reads the power source. Its zero value is not usable: set Root.
type Source struct {
	// Root is the filesystem root, "/" in production.
	Root string
	Log  *slog.Logger

	// model is the decoded model; zero means legionPro5. Tests set it.
	model model
	// guard caches the model check, which can't change while running.
	guard engine.FallbackReason
	// guarded is set once the guard check has run to completion.
	guarded bool
}

func (s *Source) path(rel string) string { return filepath.Join(s.Root, rel) }

// Read returns the current power source. The EC is preferred; any reason it
// can't be used is reported in the reading, and availability is checked on
// every call, so pwrd returns to the EC as soon as it can.
func (s *Source) Read() (engine.PowerReading, error) {
	reason := s.checkModel()
	if reason == engine.ReasonOK {
		r, reason := s.readEC()
		if reason == engine.ReasonOK {
			return s.refusedByPort(r)
		}
		return s.readFallback(reason)
	}
	return s.readFallback(reason)
}

// refusedByPort also counts a charger as refused, on battery, when a USB-C
// port is online: a port can only be online on battery if a charger is
// connected but not supplying. The EC sets APTS a moment after the port's
// uevent, with no event of its own, so without this the refusal would only
// be seen at the next resync.
func (s *Source) refusedByPort(r engine.PowerReading) (engine.PowerReading, error) {
	if r.Source != core.Battery || r.ChargerRefused {
		return r, nil
	}
	online, err := s.usbcOnline()
	if err != nil {
		return r, fmt.Errorf("power source: %w", err)
	}
	r.ChargerRefused = online
	return r, nil
}

// Subscribe calls notify on every power_supply uevent. The EC fields send no
// notification of their own, but every measured adapter change, including
// adding the slim tip while USB-C is in, sent at least one.
func (s *Source) Subscribe(ctx context.Context, notify func()) error {
	return uevent.Subscribe(ctx, s.Log, "power_supply", notify)
}

func (s *Source) checkModel() engine.FallbackReason {
	if s.guarded {
		return s.guard
	}
	m := s.model
	if m == (model{}) {
		m = legionPro5
	}
	product, err := os.ReadFile(s.path(dmiProduct))
	if err != nil {
		return engine.ReasonDMIMismatch
	}
	if strings.TrimSpace(string(product)) != m.product {
		s.guard, s.guarded = engine.ReasonDMIMismatch, true
		return s.guard
	}
	table, err := os.ReadFile(s.path(dsdt))
	if err != nil {
		// Unreadable (not root?): retry next time, without caching.
		return engine.ReasonReadError
	}
	sum := sha256.Sum256(table)
	s.guard, s.guarded = engine.ReasonOK, true
	if hex.EncodeToString(sum[:]) != m.dsdt {
		s.guard = engine.ReasonDSDTChanged
	}
	return s.guard
}

func (s *Source) readEC() (engine.PowerReading, engine.FallbackReason) {
	f, err := os.Open(s.path(ecIO))
	if err != nil {
		return engine.PowerReading{}, s.openFailure(err)
	}
	defer f.Close()
	var b [4]byte
	for i, off := range []int64{offAPTS, offWatts, offAdapt, offDGDF} {
		// One byte per read: ec_sys issues one EC transaction per byte, and
		// reading only what's needed keeps the EC traffic minimal.
		if _, err := f.ReadAt(b[i:i+1], off); err != nil {
			return engine.PowerReading{}, engine.ReasonReadError
		}
	}
	return decodeEC(b[0], b[1], b[2], b[3]), engine.ReasonOK
}

func (s *Source) openFailure(err error) engine.FallbackReason {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if entries, err := os.ReadDir(s.path(debugfs)); err != nil || len(entries) == 0 {
			return engine.ReasonDebugfsUnavailable
		}
		return engine.ReasonModuleNotLoaded
	case errors.Is(err, fs.ErrPermission):
		if b, err := os.ReadFile(s.path(lockdown)); err == nil && !bytes.Contains(b, []byte("[none]")) {
			return engine.ReasonLockdown
		}
		return engine.ReasonReadError
	default:
		return engine.ReasonReadError
	}
}

// decodeEC maps the EC adapter fields to a reading. ACMO marks the
// full-power slim tip, whether or not USB-C is also plugged in; any other
// adapter the firmware accepts is restricted like USB-C. With no adapter,
// APTS 3 means a USB-C charger the firmware refused: battery.
func decodeEC(apts, watts, adapt, dgdf byte) engine.PowerReading {
	r := engine.PowerReading{Detection: engine.DetectEC, AdapterWatts: uint32(watts), GPULevel: dgdf}
	adpt, acmo := adapt&0x80 != 0, adapt&0x08 != 0
	switch {
	case adpt && acmo:
		r.Source = core.SlimTip
	case adpt:
		r.Source = core.USBC
	default:
		r.Source = core.Battery
		r.ChargerRefused = apts&0x0F == aptsRefused
	}
	return r
}

// readFallback derives the source from power_supply: mains offline is
// battery, with a refused charger when a USB-C port negotiated power anyway;
// mains online with a USB-C port online is USB-C, though it could be both
// chargers; mains online alone is the slim tip.
func (s *Source) readFallback(reason engine.FallbackReason) (engine.PowerReading, error) {
	r := engine.PowerReading{Detection: engine.DetectFallback, Reason: reason}
	mains, err := s.online(s.path(mainsOnline))
	if err != nil {
		return r, fmt.Errorf("fallback power source: %w", err)
	}
	usbc, err := s.usbcOnline()
	if err != nil {
		return r, fmt.Errorf("fallback power source: %w", err)
	}
	switch {
	case !mains:
		r.Source = core.Battery
		r.ChargerRefused = usbc
	case usbc:
		r.Source = core.USBC
	default:
		r.Source = core.SlimTip
	}
	return r, nil
}

// usbcOnline reports whether any USB-C port has a power source attached.
func (s *Source) usbcOnline() (bool, error) {
	ports, err := filepath.Glob(s.path(ucsiOnline))
	if err != nil {
		return false, err
	}
	for _, p := range ports {
		on, err := s.online(p)
		if err != nil || on {
			return on, err
		}
	}
	return false, nil
}

func (s *Source) online(path string) (bool, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	switch strings.TrimSpace(string(b)) {
	case "1":
		return true, nil
	case "0":
		return false, nil
	}
	return false, fmt.Errorf("%s: unexpected value %q", path, b)
}
