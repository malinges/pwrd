// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os/signal"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/malinges/pwrd/internal/apiclient"
)

// aspect is one thing monitor reports: a line describing some properties,
// printed whenever any of them changes.
type aspect struct {
	keys []string
	line func(props map[string]dbus.Variant) string
}

var aspects = []aspect{
	{[]string{"SelectedProfile", "SelectionCause"}, func(p map[string]dbus.Variant) string {
		return fmt.Sprintf("selected %v %s", p["SelectedProfile"].Value(), causeText(apiclient.Prop[map[string]dbus.Variant](p, "SelectionCause")))
	}},
	{[]string{"PlatformProfile"}, func(p map[string]dbus.Variant) string {
		return fmt.Sprintf("firmware runs %v", p["PlatformProfile"].Value())
	}},
	{[]string{"AvailableProfiles"}, func(p map[string]dbus.Variant) string {
		return "available: " + strings.Join(apiclient.Prop[[]string](p, "AvailableProfiles"), ", ")
	}},
	{[]string{"PowerSource", "AdapterWatts", "ChargerRefused"}, func(p map[string]dbus.Variant) string {
		return "power source: " + sourceText(p)
	}},
	{[]string{"PowerSourceDetection", "PowerSourceDetectionReason"}, func(p map[string]dbus.Variant) string {
		return "detected by " + detectionText(p)
	}},
	{[]string{"GpuPowerLevel"}, func(p map[string]dbus.Variant) string {
		return fmt.Sprintf("dGPU power level: %v", p["GpuPowerLevel"].Value())
	}},
	{[]string{"Cpu", "CpuNotManaged", "MaxTempNotManaged"}, func(p map[string]dbus.Variant) string {
		return "cpu: " + cpuText(p)
	}},
	{[]string{"Override", "OverrideActive"}, func(p map[string]dbus.Variant) string {
		text, ok := overrideText(p)
		if !ok {
			text = "none"
		}
		return "override: " + text
	}},
	{[]string{"ConfigRevision"}, func(p map[string]dbus.Variant) string {
		return fmt.Sprintf("config revision: %v", p["ConfigRevision"].Value())
	}},
	{[]string{"Version"}, func(p map[string]dbus.Variant) string {
		return fmt.Sprintf("pwrd version: %v", p["Version"].Value())
	}},
	{[]string{"LastError"}, func(p map[string]dbus.Variant) string {
		if e := apiclient.Prop[string](p, "LastError"); e != "" {
			return "error: " + e
		}
		return "error: none"
	}},
}

// describe returns a line for each thing that differs from before to after;
// with before nil, a line for everything. Holds are reported one by one, and
// a property no aspect knows by name and value, so none goes unreported.
func describe(before, after map[string]dbus.Variant) []string {
	changed := func(k string) bool {
		b, ok := before[k]
		return before == nil || !ok || !reflect.DeepEqual(b.Value(), after[k].Value())
	}
	var lines []string
	known := map[string]bool{"Holds": true}
	// A pwrd of another version may lack some properties.
	missing := func(k string) bool { _, ok := after[k]; return !ok }
	for _, a := range aspects {
		if slices.ContainsFunc(a.keys, changed) && !slices.ContainsFunc(a.keys, missing) {
			lines = append(lines, a.line(after))
		}
		for _, k := range a.keys {
			known[k] = true
		}
	}
	// Holds have no identity on the bus, and two can read the same.
	count := map[string]int{}
	for _, h := range holdTexts(before) {
		count[h]--
	}
	for _, h := range holdTexts(after) {
		count[h]++
	}
	for _, h := range slices.Sorted(maps.Keys(count)) {
		for range -count[h] {
			lines = append(lines, "hold released: "+h)
		}
		for range count[h] {
			lines = append(lines, "hold added: "+h)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(after)) {
		if !known[k] && changed(k) {
			lines = append(lines, fmt.Sprintf("%s: %v", k, after[k].Value()))
		}
	}
	return lines
}

func holdTexts(props map[string]dbus.Variant) []string {
	holds := apiclient.Prop[[]map[string]dbus.Variant](props, "Holds")
	out := make([]string, 0, len(holds))
	for _, h := range holds {
		out = append(out, holdText(h))
	}
	return out
}

// monitorState is what monitor last reported.
type monitorState struct {
	// props are pwrd's last known properties, kept while it is down so a
	// restart reports only what changed.
	props map[string]dbus.Variant
	down  bool
}

// update returns the lines to print for what Watch reported, and the new
// state.
func (s monitorState) update(props map[string]dbus.Variant, err error) ([]string, monitorState) {
	if err != nil {
		if s.down {
			return nil, s
		}
		s.down = true
		if errors.Is(err, apiclient.ErrNotRunning) {
			return []string{"pwrd not running"}, s
		}
		return []string{"pwrd unavailable: " + err.Error()}, s
	}
	var lines []string
	if s.down {
		lines = append(lines, "pwrd started")
	}
	lines = append(lines, describe(s.props, props)...)
	return lines, monitorState{props: props}
}

// monitor prints what pwrd reports, then a timestamped line for each change,
// until interrupted.
func (c client) monitor() error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return c.pwrd.Watch(ctx, c.printer())
}

// printer returns the update function for Watch: it prints each line
// monitorState gives, with the time.
func (c client) printer() func(map[string]dbus.Variant, error) {
	var state monitorState
	return func(props map[string]dbus.Variant, err error) {
		var lines []string
		lines, state = state.update(props, err)
		stamp := time.Now().Format(time.StampMilli)
		for _, l := range lines {
			fmt.Fprintln(c.stdout, stamp, l)
		}
	}
}
