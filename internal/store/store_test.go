// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/malinges/pwrd/internal/core"
	"github.com/malinges/pwrd/internal/engine"
)

// faulty wraps osOps and fails one named step.
type faulty struct {
	osOps
	step string
}

var errInjected = errors.New("injected")

type faultyFile struct {
	*os.File
	step string
}

func (f faultyFile) Write(b []byte) (int, error) {
	if f.step == "write" {
		return 0, errInjected
	}
	return f.File.Write(b)
}

func (f faultyFile) Sync() error {
	if f.step == "sync" {
		return errInjected
	}
	return f.File.Sync()
}

func (f faultyFile) Close() error {
	err := f.File.Close()
	if f.step == "close" {
		return errInjected
	}
	return err
}

func (o faulty) CreateTemp(dir, pattern string) (file, error) {
	if o.step == "create" {
		return nil, errInjected
	}
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return nil, err
	}
	return faultyFile{f, o.step}, nil
}

func (o faulty) Rename(from, to string) error {
	if o.step == "rename" {
		return errInjected
	}
	return o.osOps.Rename(from, to)
}

func (o faulty) SyncDir(dir string) error {
	if o.step == "syncdir" {
		return errInjected
	}
	return o.osOps.SyncDir(dir)
}

func TestWriteFileFaults(t *testing.T) {
	for _, step := range []string{"create", "write", "sync", "close", "rename"} {
		dir := t.TempDir()
		path := filepath.Join(dir, "pwrd.toml")
		os.WriteFile(path, []byte("old"), 0o644)
		err := writeFile(faulty{step: step}, path, []byte("new"), 0o644)
		if !errors.Is(err, errInjected) || errors.Is(err, engine.ErrNotDurable) {
			t.Errorf("%s: err = %v", step, err)
		}
		if b, _ := os.ReadFile(path); string(b) != "old" {
			t.Errorf("%s: target changed to %q", step, b)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 1 {
			t.Errorf("%s: temp file left: %v", step, entries)
		}
	}
	// A directory fsync failure is reported, though the content is in place.
	dir := t.TempDir()
	path := filepath.Join(dir, "pwrd.toml")
	if err := writeFile(faulty{step: "syncdir"}, path, []byte("new"), 0o644); !errors.Is(err, errInjected) || !errors.Is(err, engine.ErrNotDurable) {
		t.Errorf("syncdir: err = %v", err)
	}
	if b, _ := os.ReadFile(path); string(b) != "new" {
		t.Errorf("syncdir: target holds %q", b)
	}
}

func TestWriteFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.toml")
	if err := writeFile(osOps{}, path, []byte("x"), 0o640); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0o640 {
		t.Errorf("mode = %v, %v", st.Mode(), err)
	}
}

func TestStore(t *testing.T) {
	dir := t.TempDir()
	cfg, state := filepath.Join(dir, "pwrd.toml"), filepath.Join(dir, "state.toml")
	os.WriteFile(filepath.Join(dir, ".state.toml.tmp-123"), []byte("partial"), 0o644)
	s, err := New(cfg, state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".state.toml.tmp-123")); !errors.Is(err, fs.ErrNotExist) {
		t.Error("stale temp file kept")
	}
	if _, err := s.LoadConfig(); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("LoadConfig without file: %v", err)
	}
	if m, err := s.LoadMemory(); m != (core.Memory{}) || err != nil {
		t.Errorf("LoadMemory without file = %v, %v", m, err)
	}
	m, _ := core.Memory{}.With(core.SlimTip, core.Custom)
	if err := s.SaveMemory(m); err != nil {
		t.Fatal(err)
	}
	if got, err := s.LoadMemory(); got != m || err != nil {
		t.Errorf("LoadMemory = %v, %v", got, err)
	}
	if err := s.SaveConfig([]byte("version = 1 # mine\n")); err != nil {
		t.Fatal(err)
	}
	if text, _ := s.LoadConfig(); string(text) != "version = 1 # mine\n" {
		t.Errorf("config = %q", text)
	}
	os.WriteFile(state, []byte("garbage"), 0o644)
	if _, err := s.LoadMemory(); err == nil {
		t.Error("corrupt state accepted")
	}
}

// TestKill9 kills a writer at random points and checks the file is always
// one complete version, never a mix or a truncation.
func TestKill9(t *testing.T) {
	if os.Getenv("PWRD_KILL9_CHILD") != "" {
		path := os.Getenv("PWRD_KILL9_PATH")
		for i := 0; ; i++ {
			if err := writeFile(osOps{}, path, version(i%2), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	if testing.Short() {
		t.Skip("slow")
	}
	path := filepath.Join(t.TempDir(), "state.toml")
	if err := writeFile(osOps{}, path, version(0), 0o644); err != nil {
		t.Fatal(err)
	}
	for i := range 20 {
		cmd := exec.Command(os.Args[0], "-test.run=^TestKill9$")
		cmd.Env = append(os.Environ(), "PWRD_KILL9_CHILD=1", "PWRD_KILL9_PATH="+path)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Duration(20+i*7) * time.Millisecond)
		cmd.Process.Kill()
		cmd.Wait()
		if !cmd.ProcessState.Sys().(syscall.WaitStatus).Signaled() {
			t.Fatalf("writer %d stopped by itself: %v", i, cmd.ProcessState)
		}
		b, err := os.ReadFile(path)
		if err != nil || !(bytes.Equal(b, version(0)) || bytes.Equal(b, version(1))) {
			t.Fatalf("after kill %d: %d bytes, %v", i, len(b), err)
		}
	}
	if err := removeStale(path); err != nil {
		t.Error(err)
	}
}

func version(n int) []byte {
	return bytes.Repeat([]byte("version "+strconv.Itoa(n)+"\n"), 20000)
}
