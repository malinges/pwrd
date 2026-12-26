// SPDX-License-Identifier: GPL-3.0-or-later

// Package enginetest provides fake ports and a running engine for tests.
package enginetest

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"

	"github.com/malinges/pwrd/internal/config"
	"github.com/malinges/pwrd/internal/core"
	"github.com/malinges/pwrd/internal/engine"
)

// ConfigText is the config the rig starts with: ppd's amd_pstate mapping, as
// dist/pwrd.toml ships it. It is a copy, because tests compiled into the
// package run without the source tree; a test in package engine checks that
// both resolve alike.
const ConfigText = `version = 1
battery_aware = true
remember_profile = true

[profiles.default]
governor = "performance"
epp = "performance"
boost = true
min_freq = "lowest_nonlinear"
max_freq = "max"
max_temp = "default"

[profiles.low-power]
governor = "powersave"
epp = "power"
boost = false
min_freq = "lowest"

[profiles.balanced]
governor = "powersave"
epp = "balance_performance"

[profiles.balanced.battery]
epp = "balance_power"
`

// Config is ConfigText, parsed.
func Config() core.Config {
	c, err := config.Parse([]byte(ConfigText))
	if err != nil {
		panic(err)
	}
	return c
}

// EventLog records port calls in order.
type EventLog struct {
	mu sync.Mutex
	l  []string
}

func (l *EventLog) add(e string) {
	l.mu.Lock()
	l.l = append(l.l, e)
	l.mu.Unlock()
}

// All returns the calls so far.
func (l *EventLog) All() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.l...)
}

// Sensor is a fake engine.Sensor: a value, an optional read error, and the
// notify callback registered by Subscribe.
type Sensor[T any] struct {
	mu     sync.Mutex
	v      T
	err    error
	notify func()
	reads  int
	events *EventLog
	name   string
}

func (s *Sensor[T]) Read() (T, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	s.events.add("read " + s.name)
	return s.v, s.err
}

func (s *Sensor[T]) Subscribe(_ context.Context, notify func()) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events.add("subscribe " + s.name)
	s.notify = notify
	return nil
}

// Set changes the value and notifies, as the kernel would.
func (s *Sensor[T]) Set(v T) {
	s.mu.Lock()
	s.v = v
	n := s.notify
	s.mu.Unlock()
	if n != nil {
		n()
	}
}

// SetErr makes reads fail with err (nil to stop).
func (s *Sensor[T]) SetErr(err error) {
	s.mu.Lock()
	s.err = err
	s.mu.Unlock()
}

// Fire notifies without a change.
func (s *Sensor[T]) Fire() {
	s.mu.Lock()
	n := s.notify
	s.mu.Unlock()
	n()
}

// Reads counts the reads so far.
func (s *Sensor[T]) Reads() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads
}

// Get returns the value.
func (s *Sensor[T]) Get() T {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.v
}

// CPU is a fake engine.CPU holding the applied settings.
type CPU struct {
	mu  sync.Mutex
	cur core.CPUSettings
	err error
}

func (c *CPU) Apply(s core.CPUSettings) ([]engine.CPUChange, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return nil, c.err
	}
	if c.cur == s {
		return nil, nil
	}
	c.cur = s
	return []engine.CPUChange{{Path: "policy0/settings", From: "old", To: "new"}}, nil
}

// Get returns the applied settings.
func (c *CPU) Get() core.CPUSettings {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cur
}

// Drift replaces the applied settings, as another tool writing sysfs would.
func (c *CPU) Drift(s core.CPUSettings) {
	c.mu.Lock()
	c.cur = s
	c.mu.Unlock()
}

// SetErr makes Apply fail with err (nil to stop).
func (c *CPU) SetErr(err error) {
	c.mu.Lock()
	c.err = err
	c.mu.Unlock()
}

// FirmwareTemp is the temperature limit the firmware sets by default.
const FirmwareTemp = 100

// Temp is a fake engine.TempLimiter.
type Temp struct {
	mu       sync.Mutex
	limit    uint32
	readErr  error
	writeErr error
	reads    int
}

func (l *Temp) Read() (uint32, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reads++
	return l.limit, l.readErr
}

func (l *Temp) Write(celsius uint32) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.writeErr != nil {
		return l.writeErr
	}
	l.limit = celsius
	return nil
}

// Set replaces the limit, as the firmware or another program would.
func (l *Temp) Set(celsius uint32) {
	l.mu.Lock()
	l.limit = celsius
	l.mu.Unlock()
}

// Get returns the limit.
func (l *Temp) Get() uint32 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.limit
}

// SetErrs makes reads and writes fail (nil to stop).
func (l *Temp) SetErrs(read, write error) {
	l.mu.Lock()
	l.readErr, l.writeErr = read, write
	l.mu.Unlock()
}

// Reads counts the reads so far.
func (l *Temp) Reads() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.reads
}

// Writer is a fake engine.ProfileWriter that writes into the profile
// sensor, which notifies as sysfs does. As on the hardware, the firmware has
// reset the temperature limit by the time a write returns.
type Writer struct {
	mu     sync.Mutex
	target *Sensor[core.Profile]
	temp   *Temp
	// firmwareTemp is what the firmware sets temp to on a write.
	firmwareTemp uint32
	err          error
	writes       int
}

func (w *Writer) Write(p core.Profile) error {
	w.mu.Lock()
	err, limit := w.err, w.firmwareTemp
	if err == nil {
		w.writes++
	}
	w.mu.Unlock()
	if err != nil {
		return err
	}
	w.temp.Set(limit)
	w.target.Set(p)
	return nil
}

// SetErr makes writes fail with err (nil to stop).
func (w *Writer) SetErr(err error) {
	w.mu.Lock()
	w.err = err
	w.mu.Unlock()
}

// SetFirmwareTemp sets the temperature limit of the profiles written next.
func (w *Writer) SetFirmwareTemp(celsius uint32) {
	w.mu.Lock()
	w.firmwareTemp = celsius
	w.mu.Unlock()
}

// Writes counts successful writes.
func (w *Writer) Writes() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.writes
}

// Store is a fake engine.Store recording what was saved.
type Store struct {
	mu       sync.Mutex
	file     []byte // the config file
	memories []core.Memory
	configs  [][]byte
	err      error
}

func (s *Store) LoadConfig() ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.file, nil
}

// HandEdit replaces the config file, as a user's editor would.
func (s *Store) HandEdit(text []byte) {
	s.mu.Lock()
	s.file = text
	s.mu.Unlock()
}

func (s *Store) SaveConfig(text []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil && !errors.Is(s.err, engine.ErrNotDurable) {
		return s.err
	}
	s.file = text
	s.configs = append(s.configs, text)
	return s.err
}

func (s *Store) SaveMemory(m core.Memory) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	s.memories = append(s.memories, m)
	return nil
}

// SetErr makes saves fail with err (nil to stop).
func (s *Store) SetErr(err error) {
	s.mu.Lock()
	s.err = err
	s.mu.Unlock()
}

// Saved returns every memory and config saved so far.
func (s *Store) Saved() ([]core.Memory, [][]byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]core.Memory(nil), s.memories...), append([][]byte(nil), s.configs...)
}

// LastMemory returns the last memory saved.
func (s *Store) LastMemory() core.Memory {
	m, _ := s.Saved()
	if len(m) == 0 {
		return core.Memory{}
	}
	return m[len(m)-1]
}

// Log is what the engine logged, as text.
type Log struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *Log) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *Log) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// EC is a reading from the EC.
func EC(s core.Source) engine.PowerReading {
	return engine.PowerReading{Source: s, Detection: engine.DetectEC}
}

// Rig is an engine wired to fakes.
type Rig struct {
	T       testing.TB
	Events  *EventLog
	Profile *Sensor[core.Profile]
	Power   *Sensor[engine.PowerReading]
	CPU     *CPU
	Temp    *Temp
	Writer  *Writer
	Store   *Store
	Log     *Log
	Engine  *engine.Engine
	// Feed is a status feed taken before Run, for tests that read it.
	Feed *engine.Feed

	cancel context.CancelFunc
	done   chan error
}

// New builds an engine on fakes with the given initial profile and source.
func New(t testing.TB, p core.Profile, src core.Source, mem core.Memory) *Rig {
	t.Helper()
	ev := &EventLog{}
	r := &Rig{T: t, Events: ev, CPU: &CPU{}, Temp: &Temp{limit: FirmwareTemp}, Store: &Store{file: []byte(ConfigText)}, Log: &Log{}}
	r.Profile = &Sensor[core.Profile]{v: p, events: ev, name: "profile"}
	r.Power = &Sensor[engine.PowerReading]{v: EC(src), events: ev, name: "power"}
	r.Writer = &Writer{target: r.Profile, temp: r.Temp, firmwareTemp: FirmwareTemp}
	e, err := engine.New(engine.Options{Profile: r.Profile, Power: r.Power, CPU: r.CPU, Temp: r.Temp, Writer: r.Writer, Store: r.Store,
		ConfigText: []byte(ConfigText), Memory: mem, Logger: slog.New(slog.NewTextHandler(r.Log, nil))})
	if err != nil {
		t.Fatal(err)
	}
	r.Engine, r.Feed = e, e.Feed()
	return r
}

// Start runs the engine until the test ends and waits until it is ready.
func (r *Rig) Start() {
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel, r.done = cancel, make(chan error, 1)
	go func() { r.done <- r.Engine.Run(ctx) }()
	<-r.Engine.Ready()
	r.T.Cleanup(r.Stop)
}

// Stop stops the engine and checks Run's result.
func (r *Rig) Stop() {
	if r.cancel == nil {
		return
	}
	r.cancel()
	if err := <-r.done; err != nil {
		r.T.Errorf("Run: %v", err)
	}
	r.cancel = nil
}

// Status returns the engine's status.
func (r *Rig) Status() engine.Status {
	r.T.Helper()
	st, err := r.Engine.Status(context.Background())
	if err != nil {
		r.T.Fatal(err)
	}
	return st
}
