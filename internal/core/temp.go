// SPDX-License-Identifier: GPL-3.0-or-later

package core

import (
	"fmt"
	"strconv"
)

// MaxTemp is a CPU temperature cap in °C, or MaxTempDefault, the zero value.
type MaxTemp struct{ celsius uint32 }

// MaxTempDefault is no cap: the limit stays what the firmware sets.
var MaxTempDefault = MaxTemp{}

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

// Celsius returns the cap, and false for no cap.
func (m MaxTemp) Celsius() (uint32, bool) { return m.celsius, m.celsius != 0 }

func (m MaxTemp) String() string {
	if m.celsius == 0 {
		return "default"
	}
	return strconv.FormatUint(uint64(m.celsius), 10)
}

// ParseMaxTemp parses "default" or a decimal °C value.
func ParseMaxTemp(s string) (MaxTemp, error) {
	if s == "default" {
		return MaxTempDefault, nil
	}
	n, err := strconv.ParseUint(s, 10, 32)
	if err != nil {
		return MaxTemp{}, fmt.Errorf("max_temp %q: want \"default\" or a temperature in °C", s)
	}
	return MaxCelsius(uint32(n))
}

// TempLimit tells the firmware's CPU temperature limit from the cap pwrd
// writes over it, since the hardware holds only one value. It is a value,
// like State; the zero value knows neither.
type TempLimit struct {
	// mode is the mode the firmware's limit was learned in.
	mode Profile
	// firmware is the limit to stay under, and to restore without a cap.
	firmware uint32
	// inPlace is the limit last seen in place, and trying the one pwrd last
	// set out to write. They differ until a read tells whether it took effect.
	inPlace, trying uint32
}

// Observe folds in the limit as read while the firmware runs mode. In another
// mode than before, it is the firmware's: every mode has its own limit, which
// may be the very value pwrd wrote. In the same mode, any value but pwrd's is
// taken for the firmware's, even if another program wrote it.
func (l TempLimit) Observe(mode Profile, celsius uint32) TempLimit {
	if mode != l.mode || celsius != l.inPlace && celsius != l.trying {
		return TempLimit{mode: mode, firmware: celsius, inPlace: celsius, trying: celsius}
	}
	l.inPlace, l.trying = celsius, celsius
	return l
}

// Target is the limit to have in place for the cap m: never above the
// firmware's. Call it after Observe.
func (l TempLimit) Target(m MaxTemp) uint32 {
	if c, ok := m.Celsius(); ok {
		return min(c, l.firmware)
	}
	return l.firmware
}

// Try records that the shell is about to write celsius. Call it before the
// write, which can take effect and still fail.
func (l TempLimit) Try(celsius uint32) TempLimit {
	l.trying = celsius
	return l
}

// Lowered reports whether pwrd's cap is in place, or may be: the firmware's
// limit must then be restored once there is no cap.
func (l TempLimit) Lowered() bool { return min(l.inPlace, l.trying) < l.firmware }
