// SPDX-License-Identifier: GPL-3.0-or-later

package engine_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/malinges/pwrd/internal/config"
	"github.com/malinges/pwrd/internal/core"
	"github.com/malinges/pwrd/internal/engine"
	"github.com/malinges/pwrd/internal/engine/enginetest"
)

func status(t *testing.T, r *enginetest.Rig) engine.Status {
	t.Helper()
	synctest.Wait()
	return r.Status()
}

func newRig(t *testing.T, p core.Profile, src core.Source, mem core.Memory) *enginetest.Rig {
	return enginetest.New(t, p, src, mem)
}

func ec(s core.Source) engine.PowerReading { return enginetest.EC(s) }

var ctx = context.Background()

func TestStartupSubscribesBeforeReading(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
		r.Start()
		want := []string{"subscribe profile", "subscribe power", "read profile", "read power"}
		got := r.Events.All()
		if len(got) < len(want) || !slices.Equal(got[:len(want)], want) {
			t.Fatalf("events = %v, want %v first", got, want)
		}
		if got := r.CPU.Get(); got != enginetest.Config().CPU(core.Balanced, core.SlimTip) {
			t.Errorf("CPU = %+v", got)
		}
	})
}

func TestStartupAppliesMemory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mem, _ := core.Memory{}.With(core.SlimTip, core.Performance)
		r := newRig(t, core.Balanced, core.SlimTip, mem)
		r.Start()
		if got := r.Profile.Get(); got != core.Performance {
			t.Errorf("profile = %s, want performance", got)
		}
		if st := status(t, r); st.Written != core.Performance || st.Desired.CPU.Governor != core.GovernorPerformance {
			t.Errorf("status = %+v", st)
		}
	})
}

func TestManualChangeIsRemembered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.Battery, core.Memory{})
		r.Start()
		r.Profile.Set(core.LowPower) // Fn+Q
		st := status(t, r)
		if st.Selected != core.LowPower || st.Desired.CPU.EPP != core.EPPPower {
			t.Errorf("status = %+v", st)
		}
		if p, _ := r.Store.LastMemory().Get(core.Battery); p != core.LowPower {
			t.Errorf("memory saved %v", p)
		}
		if n := r.Writer.Writes(); n != 0 {
			t.Errorf("%d writes after a manual change", n)
		}
	})
}

func TestSourceDebounceAndMemory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mem, _ := core.Memory{}.With(core.Battery, core.LowPower)
		r := newRig(t, core.Performance, core.SlimTip, mem)
		r.Start()
		r.Power.Set(ec(core.Battery))
		time.Sleep(1900 * time.Millisecond)
		if st := status(t, r); st.Source != core.SlimTip || r.Profile.Get() != core.Performance {
			t.Fatalf("switched before the debounce: %s", st.Source)
		}
		time.Sleep(200 * time.Millisecond)
		st := status(t, r)
		if st.Source != core.Battery || r.Profile.Get() != core.LowPower {
			t.Fatalf("after debounce: source %s, profile %s", st.Source, r.Profile.Get())
		}
		if st.Desired.CPU != enginetest.Config().CPU(core.LowPower, core.Battery) {
			t.Errorf("CPU = %+v", st.Desired.CPU)
		}
	})
}

func TestBurstCoalesces(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
		r.Start()
		synctest.Wait()
		before := r.Power.Reads()
		r.Engine.WhileBusy(func() { // hold the loop while the burst arrives
			for range 10 {
				r.Power.Fire()
			}
		})
		synctest.Wait()
		if got := r.Power.Reads() - before; got != 1 {
			t.Errorf("10 notifications caused %d reads, want 1", got)
		}
	})
}

// An Fn+Q press and a hold that wait together: the press is seen before the
// hold writes its profile.
func TestCommandKeepsPendingManualChange(t *testing.T) {
	for range 20 { // select picks at random among what is ready
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
			r.Start()
			r.Engine.WhileBusy(func() {
				r.Profile.Set(core.LowPower) // Fn+Q
				go r.Engine.AddHold(ctx, core.Hold{Kind: core.HoldPerformance})
				time.Sleep(time.Millisecond) // until the hold waits too
			})
			if st := status(t, r); st.Selected != core.LowPower || len(st.Holds) != 1 {
				t.Fatalf("selected %s with %d holds, want low-power with 1", st.Selected, len(st.Holds))
			}
		})
	}
}

func TestRetryAfterWriteFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
		r.Start()
		r.Writer.SetErr(errors.New("EIO"))
		if err := r.Engine.SetProfile(ctx, core.Performance, core.Caller{}); !errors.Is(err, engine.ErrNotApplied) {
			t.Fatalf("SetProfile = %v, want engine.ErrNotApplied", err)
		}
		if st := status(t, r); st.LastError == "" || st.Written != core.Balanced || st.Selected != core.Performance {
			t.Fatalf("status after failure = %+v", st)
		}
		r.Writer.SetErr(nil)
		time.Sleep(engine.RetryMin)
		if st := status(t, r); st.LastError != "" || r.Profile.Get() != core.Performance {
			t.Fatalf("not retried: %q, profile %s", st.LastError, r.Profile.Get())
		}
		// The write's own notification is not a manual change.
		if p, ok := r.Store.LastMemory().Get(core.SlimTip); !ok || p != core.Performance {
			t.Errorf("memory = %v %v", p, ok)
		}
	})
}

func TestRetryBackoffOnReadFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
		r.Start()
		synctest.Wait()
		r.Power.SetErr(errors.New("EIO"))
		r.Power.Fire()
		synctest.Wait()
		reads := r.Power.Reads()
		time.Sleep(7 * time.Second) // retries at +1, +3, +7
		synctest.Wait()
		if got := r.Power.Reads() - reads; got != 3 {
			t.Errorf("%d retries in 7 s, want 3 (1, 2, 4 s backoff)", got)
		}
	})
}

func TestStartupWaitsForFirstReading(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
		r.Profile.SetErr(errors.New("ENOENT"))
		go func() {
			time.Sleep(1500 * time.Millisecond)
			r.Profile.SetErr(nil)
		}()
		r.Start()
		if r.CPU.Get() == (core.CPUSettings{}) {
			t.Error("not applied after startup")
		}
	})
}

func TestResyncCorrectsDrift(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
		r.Start()
		want := r.CPU.Get()
		r.CPU.Drift(core.CPUSettings{}) // another tool rewrote sysfs
		time.Sleep(engine.Resync)
		synctest.Wait()
		if got := r.CPU.Get(); got != want {
			t.Errorf("drift not corrected: %+v", got)
		}
		if log := r.Log.String(); !strings.Contains(log, "CPU settings drifted, corrected") {
			t.Errorf("drift not logged:\n%s", log)
		}
	})
}

func TestCPUNotManagedIsNotAFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
		r.CPU.SetErr(fmt.Errorf("%w: amd-pstate status is \"passive\"", engine.ErrCPUNotManaged))
		r.Start()
		if st := status(t, r); st.LastError != "" || !strings.Contains(st.CPUNotManaged, "passive") {
			t.Errorf("LastError = %q, CPUNotManaged = %q", st.LastError, st.CPUNotManaged)
		}
		// Managed again but failing: the failure is LastError, the reason
		// not to manage is gone.
		r.CPU.SetErr(errors.New("write failed"))
		r.Power.Fire()
		synctest.Wait()
		if st := status(t, r); st.CPUNotManaged != "" || !strings.Contains(st.LastError, "write failed") {
			t.Errorf("LastError = %q, CPUNotManaged = %q once managed", st.LastError, st.CPUNotManaged)
		}
		r.CPU.SetErr(nil)
		r.Power.Fire()
		synctest.Wait()
		if st := status(t, r); st.CPUNotManaged != "" || st.LastError != "" {
			t.Errorf("LastError = %q, CPUNotManaged = %q once applied", st.LastError, st.CPUNotManaged)
		}
	})
}

func TestHoldIsNotRemembered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
		r.Start()
		c, err := r.Engine.AddHold(ctx, core.Hold{Kind: core.HoldPerformance, Owner: ":1.5"})
		if err != nil {
			t.Fatal(err)
		}
		if r.Profile.Get() != core.Performance {
			t.Fatalf("hold not written")
		}
		synctest.Wait()
		if mems, _ := r.Store.Saved(); len(mems) != 0 {
			t.Errorf("hold saved to memory: %v", mems)
		}
		if err := r.Engine.ReleaseHold(ctx, c); err != nil {
			t.Fatal(err)
		}
		if r.Profile.Get() != core.Balanced {
			t.Errorf("profile after release = %s", r.Profile.Get())
		}
		_, released := r.Feed.Take()
		if len(released) != 1 || released[0].Cookie != c {
			t.Errorf("feed released = %v", released)
		}
	})
}

func TestReplaceConfig(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
		r.Start()
		st := status(t, r)
		if st.Revision != config.Revision([]byte(enginetest.ConfigText)) {
			t.Fatalf("revision of defaults = %s", st.Revision)
		}
		text := []byte(enginetest.ConfigText + "# mine\n[profiles.balanced.charger]\nepp = \"power\"\nmax_freq = 3000000\n")
		if _, err := r.Engine.ReplaceConfig(ctx, text, "stale"); !errors.Is(err, engine.ErrStaleRevision) {
			t.Errorf("stale: %v", err)
		}
		if _, err := r.Engine.ReplaceConfig(ctx, []byte("version = 3\n"), st.Revision); !errors.Is(err, engine.ErrInvalidConfig) {
			t.Errorf("invalid: %v", err)
		}
		rev, err := r.Engine.ReplaceConfig(ctx, text, st.Revision)
		if err != nil || rev != config.Revision(text) {
			t.Fatalf("ReplaceConfig = %s, %v", rev, err)
		}
		_, configs := r.Store.Saved()
		if got := string(configs[0]); got != string(text) {
			t.Errorf("saved %q, want the text verbatim", got)
		}
		if got := r.CPU.Get(); got.EPP != core.EPPPower || got.MaxFreq.String() != "3000000" {
			t.Errorf("CPU = %+v", got)
		}
		r.Store.SetErr(errors.New("EROFS"))
		if _, err := r.Engine.ReplaceConfig(ctx, []byte(enginetest.ConfigText), rev); !errors.Is(err, engine.ErrNotSaved) {
			t.Errorf("save failure: %v", err)
		}
		if st := status(t, r); st.Revision != rev {
			t.Error("revision changed although the save failed")
		}
	})
}

func TestSetBatteryAware(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
		r.Start()
		if err := r.Engine.SetBatteryAware(ctx, true); !errors.Is(err, engine.ErrUnchanged) {
			t.Errorf("same value: %v", err)
		}
		if _, err := r.Engine.AddHold(ctx, core.Hold{Kind: core.HoldPerformance}); err != nil {
			t.Fatal(err)
		}
		if err := r.Engine.SetBatteryAware(ctx, false); err != nil {
			t.Fatal(err)
		}
		st := status(t, r)
		if st.Config.BatteryAware || len(st.Holds) != 0 {
			t.Errorf("status = %+v", st)
		}
		_, configs := r.Store.Saved()
		saved, err := config.Parse(configs[0])
		if err != nil || saved.BatteryAware {
			t.Errorf("saved config: %v", err)
		}
		if again := config.Format(saved); string(again) != string(configs[0]) {
			t.Errorf("saved config is not canonical:\n%s", configs[0])
		}
	})
}

// Partial and default tables resolve per source, and battery_aware off
// reads the source-less tables.
func TestReplaceConfigInherits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
		r.Start()
		text := []byte(`version = 1
battery_aware = true
remember_profile = true
[profiles.default]
governor = "powersave"
epp = "balance_performance"
boost = true
min_freq = "lowest_nonlinear"
max_freq = 4000000
max_temp = "default"
[profiles.default.charger]
boost = false
[profiles.balanced.battery]
epp = "power"
`)
		if _, err := r.Engine.ReplaceConfig(ctx, text, status(t, r).Revision); err != nil {
			t.Fatal(err)
		}
		check := func(when string, epp core.EPP, boost bool) {
			t.Helper()
			synctest.Wait()
			got := r.CPU.Get()
			if got.EPP != epp || got.Boost != boost || got.MaxFreq.String() != "4000000" || got.Governor != core.Powersave {
				t.Errorf("%s: CPU = %+v", when, got)
			}
		}
		check("slim-tip", core.EPPBalancePerformance, false)
		r.Power.Set(ec(core.Battery))
		time.Sleep(2100 * time.Millisecond)
		check("battery", core.EPPPower, true)
		if err := r.Engine.SetBatteryAware(ctx, false); err != nil {
			t.Fatal(err)
		}
		check("battery_aware off", core.EPPBalancePerformance, true)
	})
}

func TestCommandsWaitForReady(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
		c, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		if err := r.Engine.SetProfile(c, core.LowPower, core.Caller{}); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("before Run: %v", err)
		} else if !errors.Is(err, engine.ErrNotReady) {
			t.Errorf("before Run: %v, want ErrNotReady", err)
		}
	})
}

func TestStopBeforeFirstReading(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
		r.Profile.SetErr(errors.New("ENOENT"))
		c, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- r.Engine.Run(c) }()
		time.Sleep(500 * time.Millisecond)
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run = %v, want a clean stop", err)
		}
		if _, err := r.Engine.Status(ctx); !errors.Is(err, engine.ErrStopped) {
			t.Errorf("Status after the stop: %v", err)
		}
	})
}

// A cancelled command either never ran, or its result is returned: a hold
// always reaches the caller that must release it. Meant for -race too.
func TestCancelledCommands(t *testing.T) {
	r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
	r.Start()
	held := 0
	for range 1000 {
		c, cancel := context.WithCancel(ctx)
		go cancel()
		cookie, err := r.Engine.AddHold(c, core.Hold{Kind: core.HoldPerformance})
		if (cookie != 0) != (err == nil) {
			t.Fatalf("cookie %d, error %v", cookie, err)
		}
		if cookie != 0 {
			held++
		}
	}
	if got := len(r.Status().Holds); got != held {
		t.Errorf("%d holds in the engine, callers know of %d", got, held)
	}
}

func TestNewRejectsInvalidConfig(t *testing.T) {
	r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
	_, err := engine.New(engine.Options{Profile: r.Profile, Power: r.Power, CPU: r.CPU, Temp: r.Temp, Writer: r.Writer, Store: r.Store, ConfigText: []byte("version = 9\n")})
	if !errors.Is(err, engine.ErrInvalidConfig) {
		t.Errorf("New = %v", err)
	}
}

// A hand edit pwrd hasn't loaded is never overwritten.
func TestHandEditIsKept(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
		r.Start()
		edited := []byte("# by hand\n" + enginetest.ConfigText)
		r.Store.HandEdit(edited)
		if err := r.Engine.SetBatteryAware(ctx, false); !errors.Is(err, engine.ErrStaleRevision) {
			t.Errorf("SetBatteryAware: %v", err)
		}
		st := status(t, r)
		if _, err := r.Engine.ReplaceConfig(ctx, []byte(enginetest.ConfigText+"# x\n"), st.Revision); !errors.Is(err, engine.ErrStaleRevision) {
			t.Errorf("ReplaceConfig: %v", err)
		}
		if got, _ := r.Store.LoadConfig(); string(got) != string(edited) || !st.Config.BatteryAware {
			t.Errorf("file %q, battery_aware %t", got, st.Config.BatteryAware)
		}
	})
}

// A save that took effect without being durable is applied, as a restart
// would, and reported.
func TestNotDurableConfigIsApplied(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
		r.Start()
		r.Store.SetErr(engine.ErrNotDurable)
		if err := r.Engine.SetBatteryAware(ctx, false); !errors.Is(err, engine.ErrNotDurable) {
			t.Errorf("SetBatteryAware = %v", err)
		}
		st := status(t, r)
		if file, _ := r.Store.LoadConfig(); st.Config.BatteryAware || st.Revision != config.Revision(file) {
			t.Error("the engine's config is not the file's")
		}
	})
}

func TestMemorySaveIsRetried(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
		r.Start()
		r.Store.SetErr(errors.New("ENOSPC"))
		if err := r.Engine.SetProfile(ctx, core.Performance, core.Caller{}); !errors.Is(err, engine.ErrNotApplied) {
			t.Fatalf("SetProfile = %v", err)
		}
		// The profile write's own notification reconciles, and fails, again.
		synctest.Wait()
		r.Store.SetErr(nil)
		time.Sleep(2 * engine.RetryMin)
		if st := status(t, r); st.LastError != "" {
			t.Errorf("LastError = %q", st.LastError)
		}
		if p, _ := r.Store.LastMemory().Get(core.SlimTip); p != core.Performance {
			t.Errorf("saved %v", p)
		}
	})
}

// A command that applies cleanly doesn't hide a failed read, nor put off its
// retry: pwrd still runs on an old reading.
func TestCommandKeepsReadFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
		r.Start()
		wantErr := func(when string, want ...string) {
			t.Helper()
			got := status(t, r).LastError
			if len(want) == 0 && got != "" {
				t.Errorf("%s: LastError = %q", when, got)
			}
			for _, w := range want {
				if !strings.Contains(got, w) {
					t.Errorf("%s: LastError = %q, want %q in it", when, got, w)
				}
			}
		}
		r.Power.SetErr(errors.New("EIO"))
		r.Power.Fire()
		wantErr("read failed", "EIO")
		if err := r.Engine.SetOverride(ctx, core.CPUPatch{Boost: new(false)}); err != nil {
			t.Errorf("SetOverride = %v, but it was applied", err)
		}
		wantErr("after a clean command", "EIO")
		reads := r.Power.Reads()
		time.Sleep(engine.RetryMin)
		synctest.Wait()
		if got := r.Power.Reads() - reads; got != 1 {
			t.Errorf("%d reads within the first retry delay, want 1", got)
		}

		r.CPU.SetErr(errors.New("EBUSY"))
		if err := r.Engine.ClearOverride(ctx); !errors.Is(err, engine.ErrNotApplied) || strings.Contains(err.Error(), "EIO") {
			t.Errorf("ClearOverride = %v, want its own failure only", err)
		}
		wantErr("both failing", "EIO", "EBUSY")

		r.CPU.SetErr(nil)
		r.Power.SetErr(nil)
		time.Sleep(engine.Resync)
		wantErr("healed")
	})
}

// The backoff is capped at the resync period, and starts over after a success.
func TestBackoffCapAndReset(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
		r.Start()
		r.Power.SetErr(errors.New("EIO"))
		r.Power.Fire()
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		before := r.Power.Reads()
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		// At most one retry and one resync a minute.
		if got := r.Power.Reads() - before; got < 10 || got > 20 {
			t.Errorf("%d reads in 10 min of failures, want 10 to 20", got)
		}
		r.Power.SetErr(nil)
		r.Power.Fire()
		if st := status(t, r); st.LastError != "" {
			t.Fatalf("LastError = %q", st.LastError)
		}
		r.Power.SetErr(errors.New("EIO"))
		r.Power.Fire()
		synctest.Wait()
		before = r.Power.Reads()
		time.Sleep(engine.RetryMin)
		synctest.Wait()
		if r.Power.Reads() == before {
			t.Error("no retry after 1 s: the backoff did not start over")
		}
	})
}

func TestOverrideLog(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
		r.Start()
		if err := r.Engine.SetOverride(ctx, core.CPUPatch{Boost: new(false)}); err != nil {
			t.Fatal(err)
		}
		if log := r.Log.String(); !strings.Contains(log, `override="boost=false"`) {
			t.Errorf("log:\n%s", log)
		}
	})
}

// The rig's config is a copy of the shipped one, and resolves alike.
func TestRigConfigIsShipped(t *testing.T) {
	text, err := os.ReadFile("../../dist/pwrd.toml")
	if err != nil {
		t.Fatal(err)
	}
	shipped, err := config.Parse(text)
	if err != nil {
		t.Fatal(err)
	}
	rig := enginetest.Config()
	if shipped.BatteryAware != rig.BatteryAware || shipped.RememberProfile != rig.RememberProfile {
		t.Error("flags differ")
	}
	for _, aware := range []bool{true, false} {
		shipped.BatteryAware, rig.BatteryAware = aware, aware
		for _, s := range core.Sources {
			for _, p := range s.Available() {
				if got, want := rig.Resolved(p, s), shipped.Resolved(p, s); got != want {
					t.Errorf("battery_aware %t, %s on %s: rig %+v, shipped %+v", aware, p, s, got, want)
				}
			}
		}
	}
}

// The wattage changes with the source it belongs to, not before.
func TestWattsFollowSource(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
		r.Start()
		slimTip, battery := ec(core.SlimTip), ec(core.Battery)
		slimTip.AdapterWatts = 245
		r.Power.Set(slimTip)
		if st := status(t, r); st.Power != slimTip {
			t.Errorf("same source: %+v", st.Power)
		}
		r.Power.Set(battery)
		if st := status(t, r); st.Source != core.SlimTip || st.Power != slimTip {
			t.Errorf("during the debounce: %s, %+v", st.Source, st.Power)
		}
		time.Sleep(core.SourceDebounce)
		if st := status(t, r); st.Source != core.Battery || st.Power != battery {
			t.Errorf("after the debounce: %s, %+v", st.Source, st.Power)
		}
	})
}

// A refused charger reaches the status once debounced, and changes nothing
// else: the firmware runs on battery either way.
func TestChargerRefused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.Battery, core.Memory{})
		r.Start()
		before := status(t, r)
		refused := ec(core.Battery)
		refused.ChargerRefused = true
		r.Power.Set(refused)
		time.Sleep(1900 * time.Millisecond)
		if status(t, r).ChargerRefused {
			t.Fatal("refused before the debounce")
		}
		time.Sleep(200 * time.Millisecond)
		st := status(t, r)
		if !st.ChargerRefused || st.Source != core.Battery || st.Desired != before.Desired {
			t.Errorf("after the debounce: %+v", st)
		}
	})
}
