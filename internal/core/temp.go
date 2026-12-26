// SPDX-License-Identifier: GPL-3.0-or-later

package core

import (
	"fmt"
	"strconv"
)

// MaxTemp is a CPU temperature cap: none, which leaves the firmware's own
// limit alone, or one in °C. The zero value is no cap.
type MaxTemp struct{ celsius uint32 }

// MaxTempFirmware leaves the firmware's limit alone.
var MaxTempFirmware = MaxTemp{}

// minMaxTemp catches typos such as 6 for 60. The hardware accepts less, but
// that is around the idle temperature, where it only slows the CPU.
const minMaxTemp = 50

// MaxCelsius returns a cap at celsius.
func MaxCelsius(celsius uint32) (MaxTemp, error) {
	if celsius < minMaxTemp {
		return MaxTemp{}, fmt.Errorf("max_temp %d: must be at least %d °C", celsius, minMaxTemp)
	}
	return MaxTemp{celsius: celsius}, nil
}

// Celsius returns the cap, and false for none.
func (m MaxTemp) Celsius() (uint32, bool) { return m.celsius, m.celsius != 0 }

func (m MaxTemp) String() string {
	if m.celsius == 0 {
		return "firmware"
	}
	return strconv.FormatUint(uint64(m.celsius), 10)
}

// ParseMaxTemp parses "firmware" or a decimal °C value.
func ParseMaxTemp(s string) (MaxTemp, error) {
	if s == "firmware" {
		return MaxTempFirmware, nil
	}
	n, err := strconv.ParseUint(s, 10, 32)
	if err != nil {
		return MaxTemp{}, fmt.Errorf("max_temp %q: want \"firmware\" or a temperature in °C", s)
	}
	return MaxCelsius(uint32(n))
}

// TempLimit tells the firmware's CPU temperature limit from the cap pwrd
// writes over it, since the hardware holds only one value. It is a value,
// like State. The zero value knows neither.
type TempLimit struct {
	// firmware is the limit to stay under, and to restore without a cap.
	firmware uint32
	// written is pwrd's last write.
	written uint32
}

// Observe folds in the limit as read. Any value but pwrd's last write was set
// by the firmware (or by another program: they look the same).
func (l TempLimit) Observe(celsius uint32) TempLimit {
	if celsius == l.written {
		return l
	}
	return TempLimit{firmware: celsius}
}

// Target is the limit to have in place for the cap m: never above the
// firmware's. Call it after Observe.
func (l TempLimit) Target(m MaxTemp) uint32 {
	if c, ok := m.Celsius(); ok {
		return min(c, l.firmware)
	}
	return l.firmware
}

// Written records that the shell wrote celsius.
func (l TempLimit) Written(celsius uint32) TempLimit {
	l.written = celsius
	return l
}

// Lowered reports whether pwrd's last write is below the firmware's limit,
// which must then be restored once there is no cap.
func (l TempLimit) Lowered() bool { return l.written != 0 && l.written < l.firmware }
