// SPDX-License-Identifier: GPL-3.0-or-later

// Package engine is pwrd's imperative shell around core. One goroutine (Run)
// owns all state: sensor notifications, timers and API commands are
// serialized through it, so nothing needs a lock. Adapters plug in through
// the port interfaces in ports.go.
package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/malinges/pwrd/internal/config"
	"github.com/malinges/pwrd/internal/core"
)

const (
	// Resync is the period of the safety re-read and re-apply.
	Resync   = 60 * time.Second
	retryMin = time.Second
)

// Options wires an Engine. Every field except Logger is required.
type Options struct {
	Profile Sensor[core.Profile]
	Power   Sensor[PowerReading]
	CPU     CPU
	Temp    TempLimiter
	Writer  ProfileWriter
	Store   Store

	// ConfigText is the config file's content.
	ConfigText []byte
	Memory     core.Memory

	Logger *slog.Logger
}

// Engine runs pwrd's control loop. Create it with New, start Run, wait for
// Ready, then call the command methods from any goroutine.
type Engine struct {
	opts  Options
	log   *slog.Logger
	cmds  chan command
	wake  chan struct{}
	ready chan struct{}
	// stopped is closed when Run returns.
	stopped chan struct{}
	feeds   []*Feed
	// config is ConfigText parsed, the initial state's config.
	config core.Config

	// Owned by the Run goroutine.
	s core.State
	// power is the last reading that matches s's debounced source, so what
	// it says beyond the source belongs to it.
	power       PowerReading
	configText  []byte
	revision    string
	memoryDirty bool
	lastCPU     core.CPUSettings
	temp        core.TempLimit
	// cpuUnmanaged says why the CPU settings aren't applied; nil when they are.
	cpuUnmanaged error
	// tempUnmanaged says why the temperature cap isn't applied; nil when it
	// is, or when there is none.
	tempUnmanaged error
	// readErr is the last read's failure. Only a successful read clears it: a
	// command can still apply, but on an old reading.
	readErr    error
	lastErr    error
	retry      time.Duration
	retryTimer *time.Timer
	// observeTimer fires when the core asked to observe again.
	observeTimer *time.Timer
	// released collects holds removed since the last publish.
	released []core.Released
}

type command func(e *Engine)

// New parses the config and builds an Engine. An invalid config is an
// ErrInvalidConfig.
func New(opts Options) (*Engine, error) {
	if opts.Profile == nil || opts.Power == nil || opts.CPU == nil || opts.Temp == nil || opts.Writer == nil || opts.Store == nil {
		return nil, errors.New("engine: missing port")
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	cfg, err := config.Parse(opts.ConfigText)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidConfig, err)
	}
	return &Engine{
		opts:       opts,
		log:        opts.Logger,
		cmds:       make(chan command),
		wake:       make(chan struct{}, 1),
		ready:      make(chan struct{}),
		stopped:    make(chan struct{}),
		config:     cfg,
		configText: opts.ConfigText,
		revision:   config.Revision(opts.ConfigText),
	}, nil
}

// Feed returns a new status feed. Call it before Run.
func (e *Engine) Feed() *Feed {
	f := newFeed()
	e.feeds = append(e.feeds, f)
	return f
}

// Ready is closed once the first reconcile has run and commands are served.
func (e *Engine) Ready() <-chan struct{} { return e.ready }

// Notify says that something may have changed, so every input is read again
// and the state applied. It is a non-blocking send on a capacity-1 channel: a
// burst coalesces into one reconcile.
func (e *Engine) Notify() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

// Run subscribes every sensor, then reads and applies, then serves events
// and commands until ctx is done. It returns an error only if a sensor can't
// be watched. Call it once.
func (e *Engine) Run(ctx context.Context) error {
	defer close(e.stopped)

	// Subscribe before the first read, so a change during startup is seen.
	if err := e.opts.Profile.Subscribe(ctx, e.Notify); err != nil {
		return fmt.Errorf("watch platform profile: %w", err)
	}
	if err := e.opts.Power.Subscribe(ctx, e.Notify); err != nil {
		return fmt.Errorf("watch power source: %w", err)
	}

	e.retryTimer = stoppedTimer()
	e.observeTimer = stoppedTimer()
	resync := time.NewTicker(Resync)
	defer resync.Stop()

	// The first reading must succeed before there is a state to serve.
	for {
		obs, pw, err := e.read()
		e.readErr = err
		if err == nil {
			e.s = core.Start(e.config, e.opts.Memory, obs)
			e.settle(pw)
			e.log.Info("started", "profile", obs.Profile, "source", obs.Source,
				"detection", e.power.Detection, "detection_reason", e.power.Reason,
				"selected", e.s.Selected())
			break
		}
		e.fail(err)
		select {
		case <-ctx.Done():
			return nil
		case <-e.retryTimer.C:
		case <-e.wake:
		}
	}
	e.apply()
	close(e.ready)

	for {
		select {
		case <-ctx.Done():
			return nil
		case cmd := <-e.cmds:
			// Read a change already signalled first: cmd may write the
			// profile, and would overwrite an Fn+Q press unseen.
			select {
			case <-e.wake:
				e.reconcile()
			default:
			}
			cmd(e)
		case <-e.wake:
			e.reconcile()
		case <-e.observeTimer.C:
			e.reconcile()
		case <-e.retryTimer.C:
			e.reconcile()
		case <-resync.C:
			e.reconcile()
		}
	}
}

func stoppedTimer() *time.Timer {
	t := time.NewTimer(time.Hour)
	t.Stop()
	return t
}

func (e *Engine) read() (core.Observation, PowerReading, error) {
	p, err := e.opts.Profile.Read()
	if err != nil {
		return core.Observation{}, PowerReading{}, fmt.Errorf("read platform profile: %w", err)
	}
	pw, err := e.opts.Power.Read()
	if err != nil {
		return core.Observation{}, PowerReading{}, fmt.Errorf("read power source: %w", err)
	}
	return core.Observation{Profile: p, Source: pw.Source, ChargerRefused: pw.ChargerRefused}, pw, nil
}

// settle keeps pw as the reading to report, unless its source is still
// waiting out the debounce.
func (e *Engine) settle(pw PowerReading) {
	if pw.Source != e.s.Source() || pw.ChargerRefused != e.s.ChargerRefused() {
		return
	}
	if pw.Detection != e.power.Detection || pw.Reason != e.power.Reason {
		if pw.Detection == DetectFallback {
			e.log.Warn("power source detection falls back to sysfs", "reason", pw.Reason)
		} else if e.power.Detection != 0 {
			e.log.Info("power source detection uses the EC again")
		}
	}
	e.power = pw
}

// reconcile reads every input, folds it into the state and applies.
func (e *Engine) reconcile() {
	obs, pw, err := e.read()
	e.readErr = err
	if err != nil {
		e.fail(err)
		e.publish()
		return
	}
	before := e.s
	var eff core.Effects
	e.s, eff = e.s.Observe(obs, time.Now())
	e.settle(pw)
	if obs.Profile != before.Written() {
		e.log.Info("manual profile change", "profile", obs.Profile, "released_holds", len(eff.Released))
	}
	if e.s.Source() != before.Source() {
		e.log.Info("power source changed", "from", before.Source(), "to", e.s.Source(),
			"selected", e.s.Selected(), "adapter_watts", e.power.AdapterWatts)
	}
	e.effects(eff)
	e.apply()
}

func (e *Engine) effects(eff core.Effects) {
	if eff.MemoryChanged {
		e.memoryDirty = true
	}
	if eff.OverrideDropped != nil {
		e.log.Warn("override dropped: it no longer fits the config", "err", eff.OverrideDropped)
	}
	for _, r := range eff.Released {
		e.log.Info("hold released", "cookie", r.Cookie, "profile", r.Hold.Kind, "application", r.Hold.ApplicationID)
	}
	e.released = append(e.released, eff.Released...)
}

// apply makes the hardware and the state file match the state, then
// publishes the status. Failures are retried with backoff; everything is
// level-triggered, so a retry redoes whatever is still missing.
func (e *Engine) apply() error {
	var errs []error
	d := e.s.Desired()
	if d.Profile != e.s.Written() {
		if err := e.opts.Writer.Write(d.Profile); err != nil {
			errs = append(errs, fmt.Errorf("write platform profile %s: %w", d.Profile, err))
		} else {
			e.log.Info("platform profile written", "profile", d.Profile, "from", e.s.Written())
			e.s = e.s.ProfileWritten(d.Profile, time.Now())
			d = e.s.Desired()
		}
	}
	if t := e.s.WakeAt(); !t.IsZero() {
		e.observeTimer.Reset(time.Until(t))
	}

	changes, err := e.opts.CPU.Apply(d.CPU)
	if !e.unmanaged("CPU settings", &e.cpuUnmanaged, err, ErrCPUNotManaged) {
		if err != nil {
			errs = append(errs, fmt.Errorf("apply CPU settings: %w", err))
		} else {
			e.logCPU(d.CPU, changes)
		}
	}
	if err := e.applyTemp(d.Running, d.CPU.MaxTemp); err != nil {
		errs = append(errs, fmt.Errorf("apply max_temp: %w", err))
	}

	if e.memoryDirty {
		if err := e.opts.Store.SaveMemory(e.s.Memory()); err != nil {
			errs = append(errs, fmt.Errorf("save state: %w", err))
		} else {
			e.memoryDirty = false
		}
	}

	err = errors.Join(errs...)
	switch {
	case err != nil:
		e.fail(errors.Join(e.readErr, err))
	case e.readErr != nil:
		e.lastErr = e.readErr // its retry is still due
	default:
		e.succeed()
	}
	e.publish()
	return err
}

// applyTemp puts the lower of the cap and the firmware's temperature limit in
// place. It leaves the limit alone while the firmware is rewriting it, and
// when there is neither a cap nor a limit to restore.
func (e *Engine) applyTemp(mode core.Profile, maxTemp core.MaxTemp) error {
	if !e.s.FirmwareSettled() {
		return nil
	}
	if maxTemp == core.MaxTempDefault && !e.temp.Lowered() {
		e.tempUnmanaged = nil
		return nil
	}
	limit, err := e.opts.Temp.Read()
	if e.unmanaged("CPU temperature cap", &e.tempUnmanaged, err, ErrTempNotManaged) {
		return nil
	}
	if err != nil {
		return err
	}
	e.temp = e.temp.Observe(mode, limit)
	target := e.temp.Target(maxTemp)
	if target == limit {
		return nil
	}
	e.temp = e.temp.Try(target)
	if err := e.opts.Temp.Write(target); err != nil {
		return err
	}
	e.temp = e.temp.Observe(mode, target) // Write has seen it in place
	e.log.Info("CPU temperature limit written", "celsius", target, "from", limit, "max_temp", maxTemp)
	return nil
}

// unmanaged reports whether err is sentinel, meaning that what can't be
// managed, and keeps the reason in why, logging when it changes. Any other
// err, nil included, means it is managed.
func (e *Engine) unmanaged(what string, why *error, err, sentinel error) bool {
	if !errors.Is(err, sentinel) {
		if *why != nil {
			e.log.Info(what + " managed again")
			*why = nil
		}
		return false
	}
	if *why == nil || (*why).Error() != err.Error() {
		e.log.Warn(what+" not applied", "err", err)
	}
	*why = err
	return true
}

func (e *Engine) logCPU(want core.CPUSettings, changes []CPUChange) {
	if len(changes) == 0 {
		e.lastCPU = want
		return
	}
	level, msg := slog.LevelInfo, "CPU settings applied"
	if want == e.lastCPU {
		// Nothing pwrd decided changed, so someone else wrote these.
		level, msg = slog.LevelWarn, "CPU settings drifted, corrected"
	}
	e.lastCPU = want
	e.log.Log(context.Background(), level, msg, "settings", want.String(), "changes", len(changes),
		"first", changes[0].Path, "from", changes[0].From, "to", changes[0].To)
}

func (e *Engine) fail(err error) {
	if e.lastErr == nil || e.lastErr.Error() != err.Error() {
		e.log.Error("reconcile failed, will retry", "err", err)
	}
	e.lastErr = err
	if e.retry == 0 {
		e.retry = retryMin
	} else {
		e.retry = min(2*e.retry, Resync)
	}
	e.retryTimer.Reset(e.retry)
}

func (e *Engine) succeed() {
	if e.lastErr != nil {
		e.log.Info("reconcile succeeded again")
	}
	e.lastErr = nil
	e.retry = 0
	e.retryTimer.Stop()
}
