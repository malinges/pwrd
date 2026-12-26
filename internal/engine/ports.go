// SPDX-License-Identifier: GPL-3.0-or-later

package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/malinges/pwrd/internal/core"
)

// Sensor reads one input and reports when it may have changed.
type Sensor[T any] interface {
	// Read returns the current value.
	Read() (T, error)
	// Subscribe starts watching and returns once the watch is live, so a
	// change made after it returns is never missed. Each notify call means
	// "read again", nothing more; notify never blocks. The watch stops when
	// ctx is done.
	Subscribe(ctx context.Context, notify func()) error
}

// Detection is how the power source was determined.
type Detection uint8

const (
	// DetectEC: from the embedded controller's adapter fields.
	DetectEC Detection = iota + 1
	// DetectFallback: from sysfs power_supply, which can't tell USB-C alone
	// from USB-C plus the slim-tip charger.
	DetectFallback
)

func (d Detection) String() string {
	switch d {
	case DetectEC:
		return "ec"
	case DetectFallback:
		return "fallback"
	}
	return fmt.Sprintf("Detection(%d)", uint8(d))
}

// FallbackReason says why the EC read is not used. The zero value, ReasonOK,
// goes with DetectEC.
type FallbackReason uint8

const (
	ReasonOK FallbackReason = iota
	ReasonModuleNotLoaded
	ReasonDebugfsUnavailable
	ReasonLockdown
	ReasonDMIMismatch
	ReasonDSDTChanged
	ReasonReadError
)

var reasonNames = [...]string{
	ReasonOK:                 "ok",
	ReasonModuleNotLoaded:    "module-not-loaded",
	ReasonDebugfsUnavailable: "debugfs-unavailable",
	ReasonLockdown:           "lockdown",
	ReasonDMIMismatch:        "dmi-mismatch",
	ReasonDSDTChanged:        "dsdt-changed",
	ReasonReadError:          "read-error",
}

func (r FallbackReason) String() string {
	if int(r) < len(reasonNames) {
		return reasonNames[r]
	}
	return fmt.Sprintf("FallbackReason(%d)", uint8(r))
}

// PowerReading is one reading of the power source.
type PowerReading struct {
	Source core.Source
	// ChargerRefused: on battery, a charger is plugged in but the firmware
	// refused it.
	ChargerRefused bool
	Detection      Detection
	Reason         FallbackReason
	// AdapterWatts is the adapter's rated wattage; 0 when unknown or absent.
	AdapterWatts uint32
	// GPULevel is the firmware's dGPU power-limit level; 0 when unknown.
	GPULevel uint8
}

// CPUChange is one sysfs value the CPU adapter rewrote.
type CPUChange struct {
	Path     string
	From, To string
}

// ErrCPUNotManaged is returned by CPU.Apply when the CPU frequency driver is
// not in a mode pwrd manages (amd-pstate not in active mode). Nothing was
// written.
var ErrCPUNotManaged = errors.New("cpufreq driver not in a managed mode")

// CPU applies CPU settings to every cpufreq policy.
type CPU interface {
	// Apply makes every policy match s, writing only values that differ,
	// and returns what it changed. Symbolic frequencies are resolved per
	// policy, after boost is written.
	Apply(s core.CPUSettings) ([]CPUChange, error)
}

// ErrTempNotManaged is returned by TempLimiter.Read when the CPU's temperature
// limit can't be reached: no driver, or hardware it isn't known for.
var ErrTempNotManaged = errors.New("CPU temperature limit not available")

// TempLimiter reads and writes the temperature limit the CPU runs under, in
// °C. The firmware writes the same limit.
type TempLimiter interface {
	Read() (uint32, error)
	// Write returns nil only once the new limit is seen in place.
	Write(celsius uint32) error
}

// ProfileWriter writes the platform profile file.
type ProfileWriter interface {
	Write(p core.Profile) error
}

// ErrNotDurable is returned by a Store whose save took effect but may not
// survive a crash. Any other error means the file is unchanged.
var ErrNotDurable = errors.New("saved, but may not survive a crash")

// Store persists the config text and the per-source memory durably.
type Store interface {
	// LoadConfig returns the config text as it is now.
	LoadConfig() ([]byte, error)
	SaveConfig(text []byte) error
	SaveMemory(m core.Memory) error
}
