// SPDX-License-Identifier: GPL-3.0-or-later

package sysfs

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"time"

	"github.com/malinges/pwrd/internal/engine"
)

// The files of the ryzen_smu module, which passes requests to the CPU's
// system management unit (SMU).
const (
	smuTableVersion = "sys/kernel/ryzen_smu_drv/pm_table_version"
	smuTable        = "sys/kernel/ryzen_smu_drv/pm_table"
	smuArgs         = "sys/kernel/ryzen_smu_drv/smu_args"
	smuCommand      = "sys/kernel/ryzen_smu_drv/mp1_smu_cmd"
)

// What is known of one CPU, Dragon Range (Ryzen 9 8945HX). Table layouts and
// commands differ between CPUs; the table's version tells them apart.
const (
	dragonRangeTable = 0x540208
	// tempLimitOffset is where the table has the temperature limit (Tctl), a
	// float32 in °C.
	tempLimitOffset = 10 * 4
	// setTempLimit is the command that sets it, to its first argument.
	setTempLimit = 0x3f
)

// smuGap is left between two requests. The SMU refuses one that comes less
// than about 0.7 ms after another, and the module hides it: a refused read
// returns the last table again, a refused command looks like a success.
const smuGap = 20 * time.Millisecond

// TempLimit is the CPU's temperature limit, as the SMU applies it.
type TempLimit struct{ Root Root }

// known checks that the CPU is the one the constants above are for.
func (l TempLimit) known() error {
	v, err := os.ReadFile(l.Root.path(smuTableVersion))
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: the ryzen_smu module isn't loaded", engine.ErrTempNotManaged)
	}
	if err != nil {
		return err
	}
	if len(v) != 4 || binary.LittleEndian.Uint32(v) != dragonRangeTable {
		return fmt.Errorf("%w: power table version %x (little-endian) isn't the one pwrd knows, %#x", engine.ErrTempNotManaged, v, dragonRangeTable)
	}
	return nil
}

// Read returns the limit. It reads the table twice, since the first read can
// return an old one.
func (l TempLimit) Read() (uint32, error) {
	if err := l.known(); err != nil {
		return 0, err
	}
	if _, err := os.ReadFile(l.Root.path(smuTable)); err != nil {
		return 0, err
	}
	time.Sleep(smuGap)
	table, err := os.ReadFile(l.Root.path(smuTable))
	if err != nil {
		return 0, err
	}
	if len(table) < tempLimitOffset+4 {
		return 0, fmt.Errorf("%s: only %d bytes", smuTable, len(table))
	}
	celsius := math.Float32frombits(binary.LittleEndian.Uint32(table[tempLimitOffset:]))
	if !(celsius >= 1 && celsius <= 150) { // NaN included
		return 0, fmt.Errorf("%s: implausible temperature limit %v", smuTable, celsius)
	}
	return uint32(math.Round(float64(celsius))), nil
}

// Write sets the limit, then reads it back: nothing else tells a refused
// command from a successful one.
func (l TempLimit) Write(celsius uint32) error {
	if err := l.known(); err != nil {
		return err
	}
	time.Sleep(smuGap)        // the caller may just have read the table
	args := make([]byte, 6*4) // the module takes all six arguments or none
	binary.LittleEndian.PutUint32(args, celsius)
	if err := l.Root.writeValue(smuArgs, string(args)); err != nil {
		return err
	}
	if err := l.Root.writeValue(smuCommand, string(binary.LittleEndian.AppendUint32(nil, setTempLimit))); err != nil {
		return err
	}
	got, err := l.Read()
	if err != nil {
		return fmt.Errorf("check the temperature limit: %w", err)
	}
	if got != celsius {
		return fmt.Errorf("temperature limit is %d °C after writing %d", got, celsius)
	}
	return nil
}
