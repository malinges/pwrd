// SPDX-License-Identifier: GPL-3.0-or-later

package sysfs

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/malinges/pwrd/internal/core"
	"github.com/malinges/pwrd/internal/engine"
)

// The CPU settings of ppd's mapping.
var (
	lowPower    = core.CPUSettings{Governor: core.Powersave, EPP: core.EPPPower, Boost: false, MinFreq: core.MinLowest}
	balanced    = core.CPUSettings{Governor: core.Powersave, EPP: core.EPPBalancePerformance, Boost: true, MinFreq: core.MinLowestNonlinear}
	performance = core.CPUSettings{Governor: core.GovernorPerformance, EPP: core.EPPPerformance, Boost: true, MinFreq: core.MinLowestNonlinear}
)

func writeFile(t *testing.T, root Root, rel, v string) {
	t.Helper()
	p := root.path(rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(v+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, root Root, rel string) string {
	t.Helper()
	v, err := root.readValue(rel)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

const classProfile = "sys/class/platform-profile/platform-profile-0/profile"

// profileRoot has one handler, as on the Legion.
func profileRoot(t *testing.T) (Root, Profile) {
	root := Root(t.TempDir())
	writeFile(t, root, classProfile, "balanced")
	p, err := NewProfile(root, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	return root, p
}

func TestProfileReadWrite(t *testing.T) {
	root, p := profileRoot(t)
	if v, err := p.Read(); err != nil || v != core.Balanced {
		t.Fatalf("Read = %v, %v", v, err)
	}
	// custom is the profile the legacy file refuses.
	if err := p.Write(core.Custom); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, root, classProfile); got != "custom" {
		t.Errorf("file = %q", got)
	}
	writeFile(t, root, classProfile, "turbo")
	if _, err := p.Read(); err == nil {
		t.Error("unknown value accepted")
	}
	os.Remove(root.path(classProfile))
	if err := p.Write(core.Balanced); err == nil {
		t.Error("Write created a missing sysfs file")
	}
}

func TestNewProfileWantsOneHandler(t *testing.T) {
	none := Root(t.TempDir())
	two := Root(t.TempDir())
	writeFile(t, two, classProfile, "balanced")
	writeFile(t, two, "sys/class/platform-profile/platform-profile-1/profile", "balanced")
	for name, root := range map[string]Root{"none": none, "two": two} {
		if _, err := NewProfile(root, slog.Default()); err == nil {
			t.Errorf("%s: NewProfile succeeded", name)
		}
	}
}

func TestProfileSubscribe(t *testing.T) {
	root, p := profileRoot(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := make(chan struct{}, 10)
	if err := p.Subscribe(ctx, func() { events <- struct{}{} }); err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, classProfile, "performance")
	select {
	case <-events:
	case <-time.After(5 * time.Second):
		t.Fatal("no notification")
	}
	cancel()
	time.Sleep(50 * time.Millisecond)
	for len(events) > 0 {
		<-events
	}
	writeFile(t, root, classProfile, "balanced")
	select {
	case <-events:
		t.Fatal("notified after cancel")
	case <-time.After(100 * time.Millisecond):
	}
}

// cpuRoot builds two policies with the Legion's values.
func cpuRoot(t *testing.T, status string) Root {
	root := Root(t.TempDir())
	writeFile(t, root, pstateStatus, status)
	for _, p := range []string{"policy0", "policy1"} {
		dir := "sys/devices/system/cpu/cpufreq/" + p + "/"
		for attr, v := range map[string]string{
			"scaling_governor":                 "performance",
			"energy_performance_preference":    "performance",
			"boost":                            "1",
			"cpuinfo_min_freq":                 "427803",
			"amd_pstate_lowest_nonlinear_freq": "1480856",
			"cpuinfo_max_freq":                 "5462711",
			"scaling_min_freq":                 "1480856",
			"scaling_max_freq":                 "4500000",
		} {
			writeFile(t, root, dir+attr, v)
		}
	}
	return root
}

func TestCPUApply(t *testing.T) {
	root := cpuRoot(t, "active")
	c := CPU{Root: root}
	s := lowPower
	changes, err := c.Apply(s)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 2*5 {
		t.Errorf("%d changes, want 10: %v", len(changes), changes)
	}
	if changes[0].Path != "sys/devices/system/cpu/cpufreq/policy0/scaling_governor" || changes[1].To != "power" {
		t.Errorf("governor must be written before EPP: %v", changes[:2])
	}
	for _, p := range []string{"policy0", "policy1"} {
		dir := "sys/devices/system/cpu/cpufreq/" + p + "/"
		for attr, want := range map[string]string{
			"scaling_governor": "powersave", "energy_performance_preference": "power", "boost": "0",
			"scaling_min_freq": "427803", "scaling_max_freq": "5462711",
		} {
			if got := readFile(t, root, dir+attr); got != want {
				t.Errorf("%s%s = %q, want %q", dir, attr, got, want)
			}
		}
	}
	if changes, err := c.Apply(s); err != nil || len(changes) != 0 {
		t.Errorf("second Apply changed %v, %v", changes, err)
	}
}

func TestCPUMaxCap(t *testing.T) {
	root := cpuRoot(t, "active")
	c := CPU{Root: root}
	s := performance
	for _, tt := range []struct {
		cap  uint32
		want string
	}{{4000000, "4000000"}, {9000000, "5462711"}, {1000, "1480856"}} {
		s.MaxFreq, _ = core.MaxKHz(tt.cap)
		if _, err := c.Apply(s); err != nil {
			t.Fatal(err)
		}
		if got := readFile(t, root, "sys/devices/system/cpu/cpufreq/policy0/scaling_max_freq"); got != tt.want {
			t.Errorf("cap %d: scaling_max_freq = %s, want %s", tt.cap, got, tt.want)
		}
	}
}

func TestCPUWritesMaxFirstWhenRaisingMinAboveIt(t *testing.T) {
	root := cpuRoot(t, "active")
	writeFile(t, root, "sys/devices/system/cpu/cpufreq/policy0/scaling_max_freq", "1000000")
	writeFile(t, root, "sys/devices/system/cpu/cpufreq/policy0/scaling_min_freq", "427803")
	changes, err := (CPU{Root: root}).Apply(balanced)
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, ch := range changes {
		if filepath.Dir(ch.Path) == "sys/devices/system/cpu/cpufreq/policy0" {
			order = append(order, filepath.Base(ch.Path))
		}
	}
	if n := len(order); n < 2 || order[n-2] != "scaling_max_freq" || order[n-1] != "scaling_min_freq" {
		t.Errorf("write order %v", order)
	}
}

func TestCPUNotActive(t *testing.T) {
	for _, status := range []string{"passive", "guided", "off"} {
		_, err := (CPU{Root: cpuRoot(t, status)}).Apply(balanced)
		if !errors.Is(err, engine.ErrCPUNotManaged) {
			t.Errorf("%s: %v", status, err)
		}
	}
	if _, err := (CPU{Root: Root(t.TempDir())}).Apply(balanced); !errors.Is(err, engine.ErrCPUNotManaged) {
		t.Errorf("no amd_pstate: %v", err)
	}
}

func TestCPUMissingAttribute(t *testing.T) {
	root := cpuRoot(t, "active")
	os.Remove(root.path("sys/devices/system/cpu/cpufreq/policy1/amd_pstate_lowest_nonlinear_freq"))
	changes, err := (CPU{Root: root}).Apply(balanced)
	if err == nil {
		t.Fatal("missing attribute not reported")
	}
	if got := readFile(t, root, "sys/devices/system/cpu/cpufreq/policy0/scaling_governor"); got != "powersave" || len(changes) == 0 {
		t.Error("one broken policy stopped the others")
	}
}
