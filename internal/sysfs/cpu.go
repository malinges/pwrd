// SPDX-License-Identifier: GPL-3.0-or-later

package sysfs

import (
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"

	"github.com/malinges/pwrd/internal/core"
	"github.com/malinges/pwrd/internal/engine"
)

const (
	pstateStatus = "sys/devices/system/cpu/amd_pstate/status"
	policies     = "sys/devices/system/cpu/cpufreq/policy*"
)

// CPU applies CPU settings to every amd-pstate cpufreq policy.
type CPU struct{ Root Root }

// Apply writes, per policy and in this order: the governor (amd-pstate
// rejects any EPP but performance under the performance governor), the EPP,
// boost, then the frequency limits, resolved after boost because
// cpuinfo_max_freq drops to the nominal clock while boost is off. Only values
// that differ are written. Policies are enumerated on every call, so
// hotplugged CPUs are covered.
func (c CPU) Apply(s core.CPUSettings) ([]engine.CPUChange, error) {
	status, err := c.Root.readValue(pstateStatus)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", engine.ErrCPUNotManaged, err)
	}
	if status != "active" {
		return nil, fmt.Errorf("%w: amd-pstate status is %q, not \"active\"", engine.ErrCPUNotManaged, status)
	}
	dirs, err := filepath.Glob(c.Root.path(policies))
	if err != nil {
		return nil, err
	}
	if len(dirs) == 0 {
		return nil, errors.New("no cpufreq policies")
	}
	sort.Strings(dirs)

	var changes []engine.CPUChange
	var errs []error
	for _, dir := range dirs {
		rel, _ := filepath.Rel(string(c.Root), dir)
		ch, err := c.applyPolicy(rel, s)
		changes = append(changes, ch...)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", filepath.Base(dir), err))
		}
	}
	return changes, errors.Join(errs...)
}

func (c CPU) applyPolicy(dir string, s core.CPUSettings) ([]engine.CPUChange, error) {
	var changes []engine.CPUChange
	set := func(attr, v string) error {
		rel := filepath.Join(dir, attr)
		cur, err := c.Root.readValue(rel)
		if err != nil {
			return err
		}
		if cur == v {
			return nil
		}
		if err := c.Root.writeValue(rel, v); err != nil {
			return err
		}
		changes = append(changes, engine.CPUChange{Path: rel, From: cur, To: v})
		return nil
	}
	boost := "0"
	if s.Boost {
		boost = "1"
	}
	for _, w := range [][2]string{
		{"scaling_governor", s.Governor.String()},
		{"energy_performance_preference", s.EPP.String()},
		{"boost", boost},
	} {
		if err := set(w[0], w[1]); err != nil {
			return changes, err
		}
	}

	minAttr := "cpuinfo_min_freq"
	if s.MinFreq == core.MinLowestNonlinear {
		minAttr = "amd_pstate_lowest_nonlinear_freq"
	}
	minKHz, err := c.readKHz(filepath.Join(dir, minAttr))
	if err != nil {
		return changes, err
	}
	maxKHz, err := c.readKHz(filepath.Join(dir, "cpuinfo_max_freq"))
	if err != nil {
		return changes, err
	}
	if capKHz, ok := s.MaxFreq.KHz(); ok {
		// A cap above the hardware maximum is the maximum; below the minimum,
		// the minimum, so the limits stay ordered.
		maxKHz = max(min(uint64(capKHz), maxKHz), minKHz)
	}
	curMax, err := c.readKHz(filepath.Join(dir, "scaling_max_freq"))
	if err != nil {
		return changes, err
	}
	// Keep min <= max at every step: raise max before min when min goes
	// above the current max.
	order := []string{"scaling_min_freq", "scaling_max_freq"}
	if minKHz > curMax {
		order = []string{"scaling_max_freq", "scaling_min_freq"}
	}
	want := map[string]uint64{"scaling_min_freq": minKHz, "scaling_max_freq": maxKHz}
	for _, attr := range order {
		if err := set(attr, strconv.FormatUint(want[attr], 10)); err != nil {
			return changes, err
		}
	}
	return changes, nil
}

func (c CPU) readKHz(rel string) (uint64, error) {
	v, err := c.Root.readValue(rel)
	if err != nil {
		return 0, err
	}
	n, err := strconv.ParseUint(v, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", rel, err)
	}
	return n, nil
}
