// SPDX-License-Identifier: GPL-3.0-or-later

package engine

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/malinges/pwrd/internal/config"
	"github.com/malinges/pwrd/internal/core"
)

// sensor is a fake Sensor: a value, an optional read error, and the notify
// callback registered by Subscribe.
type sensor[T any] struct {
	mu     sync.Mutex
	v      T
	err    error
	notify func()
	reads  int
	events *eventLog
	name   string
}

type eventLog struct {
	mu sync.Mutex
	l  []string
}

func (l *eventLog) add(e string) {
	l.mu.Lock()
	l.l = append(l.l, e)
	l.mu.Unlock()
}

func (l *eventLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.l...)
}

func (s *sensor[T]) Read() (T, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	s.events.add("read " + s.name)
	return s.v, s.err
}

func (s *sensor[T]) Subscribe(_ context.Context, notify func()) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events.add("subscribe " + s.name)
	s.notify = notify
	return nil
}

func (s *sensor[T]) set(v T) {
	s.mu.Lock()
	s.v = v
	n := s.notify
	s.mu.Unlock()
	n()
}

func (s *sensor[T]) setErr(err error) {
	s.mu.Lock()
	s.err = err
	s.mu.Unlock()
}

func (s *sensor[T]) fire() {
	s.mu.Lock()
	n := s.notify
	s.mu.Unlock()
	n()
}

func (s *sensor[T]) readCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads
}

func (s *sensor[T]) get() T {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.v
}

type fakeCPU struct {
	mu      sync.Mutex
	cur     core.CPUSettings
	err     error
	applied int
}

func (c *fakeCPU) Apply(s core.CPUSettings) ([]CPUChange, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return nil, c.err
	}
	c.applied++
	if c.cur == s {
		return nil, nil
	}
	c.cur = s
	return []CPUChange{{Path: "policy0/x", From: "a", To: "b"}}, nil
}

func (c *fakeCPU) get() core.CPUSettings {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cur
}

// writer writes into the profile sensor, which notifies as sysfs does.
type writer struct {
	mu     sync.Mutex
	target *sensor[core.Profile]
	err    error
	writes []core.Profile
}

func (w *writer) Write(p core.Profile) error {
	w.mu.Lock()
	err := w.err
	if err == nil {
		w.writes = append(w.writes, p)
	}
	w.mu.Unlock()
	if err != nil {
		return err
	}
	w.target.set(p)
	return nil
}

type store struct {
	mu       sync.Mutex
	memories []core.Memory
	configs  [][]byte
	err      error
}

func (s *store) SaveConfig(text []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	s.configs = append(s.configs, text)
	return nil
}

func (s *store) SaveMemory(m core.Memory) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	s.memories = append(s.memories, m)
	return nil
}

func (s *store) setErr(err error) {
	s.mu.Lock()
	s.err = err
	s.mu.Unlock()
}

func (s *store) saved() ([]core.Memory, [][]byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]core.Memory(nil), s.memories...), append([][]byte(nil), s.configs...)
}

func (w *writer) setErr(err error) {
	w.mu.Lock()
	w.err = err
	w.mu.Unlock()
}

func (w *writer) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.writes)
}

func (s *store) lastMemory() core.Memory {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.memories) == 0 {
		return core.Memory{}
	}
	return s.memories[len(s.memories)-1]
}

type rig struct {
	t       *testing.T
	events  eventLog
	profile *sensor[core.Profile]
	power   *sensor[PowerReading]
	cpu     *fakeCPU
	writer  *writer
	store   *store
	e       *Engine
	feed    *Feed
	cancel  context.CancelFunc
	done    chan error
}

func ec(s core.Source) PowerReading { return PowerReading{Source: s, Detection: DetectEC} }

func newRig(t *testing.T, p core.Profile, src core.Source, mem core.Memory) *rig {
	r := &rig{t: t, cpu: &fakeCPU{}, store: &store{}}
	r.profile = &sensor[core.Profile]{v: p, events: &r.events, name: "profile"}
	r.power = &sensor[PowerReading]{v: ec(src), events: &r.events, name: "power"}
	r.writer = &writer{target: r.profile}
	e, err := New(Options{Profile: r.profile, Power: r.power, CPU: r.cpu, Writer: r.writer, Store: r.store,
		Memory: mem, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	r.e, r.feed = e, e.Feed()
	return r
}

func (r *rig) start() {
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel, r.done = cancel, make(chan error, 1)
	go func() { r.done <- r.e.Run(ctx) }()
	<-r.e.Ready()
	r.t.Cleanup(r.stop)
}

func (r *rig) stop() {
	if r.cancel == nil {
		return
	}
	r.cancel()
	if err := <-r.done; err != nil {
		r.t.Errorf("Run: %v", err)
	}
	r.cancel = nil
}

func (r *rig) status() Status {
	r.t.Helper()
	synctest.Wait()
	st, err := r.e.Status(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	return st
}

var ctx = context.Background()

func TestStartupSubscribesBeforeReading(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
		r.start()
		want := []string{"subscribe profile", "subscribe power", "read profile", "read power"}
		got := r.events.all()
		for i, w := range want {
			if got[i] != w {
				t.Fatalf("event %d = %q, want %q (all: %v)", i, got[i], w, got)
			}
		}
		if got := r.cpu.get(); got != core.DefaultConfig().CPU(core.Balanced, core.TierSlimTip) {
			t.Errorf("CPU = %+v", got)
		}
	})
}

func TestStartupAppliesMemory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mem, _ := core.Memory{}.With(core.TierSlimTip, core.Performance)
		r := newRig(t, core.Balanced, core.SlimTip, mem)
		r.start()
		if got := r.profile.get(); got != core.Performance {
			t.Errorf("profile = %s, want performance", got)
		}
		if st := r.status(); st.Written != core.Performance || st.Desired.CPU.Governor != core.GovernorPerformance {
			t.Errorf("status = %+v", st)
		}
	})
}

func TestManualChangeIsRemembered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.Battery, core.Memory{})
		r.start()
		r.profile.set(core.LowPower) // Fn+Q
		st := r.status()
		if st.Selected != core.LowPower || st.Desired.CPU.EPP != core.EPPPower {
			t.Errorf("status = %+v", st)
		}
		if p, _ := r.store.lastMemory().Get(core.TierBattery); p != core.LowPower {
			t.Errorf("memory saved %v", p)
		}
		if n := r.writer.count(); n != 0 {
			t.Errorf("%d writes after a manual change", n)
		}
	})
}

func TestSourceDebounceAndMemory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mem, _ := core.Memory{}.With(core.TierBattery, core.LowPower)
		r := newRig(t, core.Performance, core.SlimTip, mem)
		r.start()
		r.power.set(ec(core.Battery))
		time.Sleep(1900 * time.Millisecond)
		if st := r.status(); st.Source != core.SlimTip || r.profile.get() != core.Performance {
			t.Fatalf("switched before the debounce: %s", st.Source)
		}
		time.Sleep(200 * time.Millisecond)
		st := r.status()
		if st.Source != core.Battery || r.profile.get() != core.LowPower {
			t.Fatalf("after debounce: source %s, profile %s", st.Source, r.profile.get())
		}
		if st.Desired.CPU != core.DefaultConfig().CPU(core.LowPower, core.TierBattery) {
			t.Errorf("CPU = %+v", st.Desired.CPU)
		}
	})
}

func TestBurstCoalesces(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
		r.start()
		synctest.Wait()
		before := r.power.readCount()
		r.e.cmds <- func(*Engine) { // hold the loop while the burst arrives
			for range 10 {
				r.power.fire()
			}
		}
		synctest.Wait()
		if got := r.power.readCount() - before; got != 1 {
			t.Errorf("10 notifications caused %d reads, want 1", got)
		}
	})
}

func TestRetryAfterWriteFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
		r.start()
		r.writer.setErr(errors.New("EIO"))
		if err := r.e.SetProfile(ctx, core.Performance); !errors.Is(err, ErrNotApplied) {
			t.Fatalf("SetProfile = %v, want ErrNotApplied", err)
		}
		if st := r.status(); st.LastError == "" || st.Written != core.Balanced || st.Selected != core.Performance {
			t.Fatalf("status after failure = %+v", st)
		}
		r.writer.setErr(nil)
		time.Sleep(retryMin)
		if st := r.status(); st.LastError != "" || r.profile.get() != core.Performance {
			t.Fatalf("not retried: %q, profile %s", st.LastError, r.profile.get())
		}
		// The write's own notification is not a manual change.
		if p, ok := r.store.lastMemory().Get(core.TierSlimTip); !ok || p != core.Performance {
			t.Errorf("memory = %v %v", p, ok)
		}
	})
}

func TestRetryBackoffOnReadFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
		r.start()
		synctest.Wait()
		r.power.setErr(errors.New("EIO"))
		r.power.fire()
		synctest.Wait()
		reads := r.power.readCount()
		time.Sleep(7 * time.Second) // retries at +1, +3, +7
		synctest.Wait()
		if got := r.power.readCount() - reads; got != 3 {
			t.Errorf("%d retries in 7 s, want 3 (1, 2, 4 s backoff)", got)
		}
	})
}

func TestStartupWaitsForFirstReading(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
		r.profile.err = errors.New("ENOENT")
		go func() {
			time.Sleep(1500 * time.Millisecond)
			r.profile.setErr(nil)
		}()
		r.start()
		if r.cpu.get() == (core.CPUSettings{}) {
			t.Error("not applied after startup")
		}
	})
}

func TestResyncCorrectsDrift(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
		r.start()
		want := r.cpu.get()
		r.cpu.mu.Lock()
		r.cpu.cur = core.CPUSettings{} // another tool rewrote sysfs
		r.cpu.mu.Unlock()
		time.Sleep(DefaultResync)
		synctest.Wait()
		if got := r.cpu.get(); got != want {
			t.Errorf("drift not corrected: %+v", got)
		}
	})
}

func TestCPUNotManagedIsNotAFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
		r.cpu.err = ErrCPUNotManaged
		r.start()
		if st := r.status(); st.LastError != "" {
			t.Errorf("LastError = %q", st.LastError)
		}
	})
}

func TestHoldIsNotRemembered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
		r.start()
		c, err := r.e.AddHold(ctx, core.Hold{Kind: core.HoldPerformance, Owner: ":1.5"})
		if err != nil {
			t.Fatal(err)
		}
		if r.profile.get() != core.Performance {
			t.Fatalf("hold not written")
		}
		synctest.Wait()
		if mems, _ := r.store.saved(); len(mems) != 0 {
			t.Errorf("hold saved to memory: %v", mems)
		}
		if err := r.e.ReleaseHold(ctx, c); err != nil {
			t.Fatal(err)
		}
		if r.profile.get() != core.Balanced {
			t.Errorf("profile after release = %s", r.profile.get())
		}
		_, released := r.feed.Take()
		if len(released) != 1 || released[0].Cookie != c {
			t.Errorf("feed released = %v", released)
		}
	})
}

func TestSetProfileUnlessCurrentKeepsHolds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
		r.start()
		if _, err := r.e.AddHold(ctx, core.Hold{Kind: core.HoldPerformance}); err != nil {
			t.Fatal(err)
		}
		if err := r.e.SetProfileUnlessCurrent(ctx, core.Performance); err != nil {
			t.Fatal(err)
		}
		if st := r.status(); len(st.Holds) != 1 || st.Selected != core.Balanced {
			t.Errorf("status = %+v", st)
		}
		if err := r.e.SetProfileUnlessCurrent(ctx, core.LowPower); err != nil {
			t.Fatal(err)
		}
		if st := r.status(); len(st.Holds) != 0 || st.Selected != core.LowPower {
			t.Errorf("status = %+v", st)
		}
	})
}

func TestReplaceConfig(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
		r.start()
		st := r.status()
		if st.Revision != revisionOf(config.Format(core.DefaultConfig())) {
			t.Fatalf("revision of defaults = %s", st.Revision)
		}
		text := []byte("version = 1\n# mine\n[profiles.balanced]\ngovernor = \"powersave\"\nepp = \"power\"\nboost = false\nmin_freq = \"lowest\"\nmax_freq = 3000000\n")
		if _, err := r.e.ReplaceConfig(ctx, text, "stale"); !errors.Is(err, ErrStaleRevision) {
			t.Errorf("stale: %v", err)
		}
		if _, err := r.e.ReplaceConfig(ctx, []byte("version = 3\n"), st.Revision); !errors.Is(err, ErrInvalidConfig) {
			t.Errorf("invalid: %v", err)
		}
		rev, err := r.e.ReplaceConfig(ctx, text, st.Revision)
		if err != nil || rev != revisionOf(text) {
			t.Fatalf("ReplaceConfig = %s, %v", rev, err)
		}
		_, configs := r.store.saved()
		if got := string(configs[0]); got != string(text) {
			t.Errorf("saved %q, want the text verbatim", got)
		}
		if got := r.cpu.get(); got.EPP != core.EPPPower || got.MaxFreq.String() != "3000000" {
			t.Errorf("CPU = %+v", got)
		}
		r.store.setErr(errors.New("EROFS"))
		if _, err := r.e.ReplaceConfig(ctx, config.Format(core.DefaultConfig()), rev); !errors.Is(err, ErrNotSaved) {
			t.Errorf("save failure: %v", err)
		}
		if st := r.status(); st.Revision != rev {
			t.Error("revision changed although the save failed")
		}
	})
}

func TestSetBatteryAware(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
		r.start()
		if err := r.e.SetBatteryAware(ctx, true); !errors.Is(err, ErrUnchanged) {
			t.Errorf("same value: %v", err)
		}
		if _, err := r.e.AddHold(ctx, core.Hold{Kind: core.HoldPerformance}); err != nil {
			t.Fatal(err)
		}
		if err := r.e.SetBatteryAware(ctx, false); err != nil {
			t.Fatal(err)
		}
		st := r.status()
		if st.Config.BatteryAware || len(st.Holds) != 0 {
			t.Errorf("status = %+v", st)
		}
		_, configs := r.store.saved()
		saved, err := config.Parse(configs[0])
		if err != nil || saved.BatteryAware {
			t.Errorf("saved config: %v", err)
		}
	})
}

func TestCommandsWaitForReady(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
		c, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		if err := r.e.SetProfile(c, core.LowPower); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("before Run: %v", err)
		}
	})
}
