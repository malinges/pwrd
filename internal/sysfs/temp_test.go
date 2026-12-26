// SPDX-License-Identifier: GPL-3.0-or-later

package sysfs

import (
	"encoding/binary"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/malinges/pwrd/internal/engine"
)

// table is a power table of the real size with the given limit.
func table(limit float32) string {
	b := make([]byte, 2256)
	binary.LittleEndian.PutUint32(b[40:], math.Float32bits(limit))
	return string(b)
}

// writeBytes is writeFile without the newline: the module's files are binary.
func writeBytes(t *testing.T, root Root, rel, v string) {
	t.Helper()
	p := root.path(rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(v), 0o644); err != nil {
		t.Fatal(err)
	}
}

// smuRoot is a root with a ryzen_smu of the known version, limit in place.
func smuRoot(t *testing.T, limit float32) Root {
	t.Helper()
	root := Root(t.TempDir())
	writeBytes(t, root, smuTableVersion, "\x08\x02\x54\x00")
	writeBytes(t, root, smuTable, table(limit))
	writeBytes(t, root, smuArgs, strings.Repeat("\xff", 24))
	writeBytes(t, root, smuCommand, "\x01\x00\x00\x00")
	return root
}

func TestTempLimitRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		if got, err := (TempLimit{smuRoot(t, 64.9999)}).Read(); err != nil || got != 65 {
			t.Errorf("Read = %d, %v, want 65", got, err)
		}
	})
}

// The first read returns an old table; the second one counts.
func TestTempLimitReadsPastAnOldTable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root := smuRoot(t, 65)
		time.AfterFunc(smuGap/2, func() { writeBytes(t, root, smuTable, table(100)) })
		if got, err := (TempLimit{root}).Read(); err != nil || got != 100 {
			t.Errorf("Read = %d, %v, want 100", got, err)
		}
	})
}

func TestTempLimitReadErrors(t *testing.T) {
	for name, tt := range map[string]struct {
		change    func(t *testing.T, root Root)
		unmanaged bool
		want      string
	}{
		"no module": {func(t *testing.T, root Root) {
			if err := os.RemoveAll(root.path("sys")); err != nil {
				t.Fatal(err)
			}
		}, true, "isn't loaded"},
		"another CPU":   {func(t *testing.T, root Root) { writeBytes(t, root, smuTableVersion, "\x05\x00\x24\x00") }, true, "05002400"},
		"short version": {func(t *testing.T, root Root) { writeBytes(t, root, smuTableVersion, "\x08") }, true, "version"},
		"short table":   {func(t *testing.T, root Root) { writeBytes(t, root, smuTable, table(65)[:43]) }, false, "43 bytes"},
		"empty table":   {func(t *testing.T, root Root) { writeBytes(t, root, smuTable, table(0)) }, false, "implausible"},
		"not a number":  {func(t *testing.T, root Root) { writeBytes(t, root, smuTable, table(float32(math.NaN()))) }, false, "implausible"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				root := smuRoot(t, 65)
				tt.change(t, root)
				_, err := TempLimit{root}.Read()
				if err == nil || errors.Is(err, engine.ErrTempNotManaged) != tt.unmanaged || !strings.Contains(err.Error(), tt.want) {
					t.Errorf("Read error %v, want %q (not managed: %v)", err, tt.want, tt.unmanaged)
				}
			})
		})
	}
}

func TestTempLimitWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root := smuRoot(t, 100)
		start := time.Now()
		// The SMU applies the command while Write waits to read it back.
		time.AfterFunc(smuGap+smuGap/2, func() {
			if got := readFile(t, root, smuCommand); got != "\x3f\x00\x00\x00" {
				t.Errorf("command = %q after %v", got, time.Since(start))
			}
			writeBytes(t, root, smuTable, table(65))
		})
		if err := (TempLimit{root}).Write(65); err != nil {
			t.Fatal(err)
		}
		if got, want := readFile(t, root, smuArgs), "A"+strings.Repeat("\x00", 23); got != want {
			t.Errorf("arguments = %q, want %q", got, want)
		}
	})
}

// The module reports a refused command as a success, so only the table shows it.
func TestTempLimitWriteRefused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		err := TempLimit{smuRoot(t, 100)}.Write(65)
		if err == nil || !strings.Contains(err.Error(), "100 °C after writing 65") {
			t.Errorf("Write = %v", err)
		}
	})
}

// A CPU pwrd doesn't know must never be sent a command.
func TestTempLimitWriteUnknownCPU(t *testing.T) {
	root := smuRoot(t, 100)
	writeBytes(t, root, smuTableVersion, "\x05\x00\x24\x00")
	if err := (TempLimit{root}).Write(65); !errors.Is(err, engine.ErrTempNotManaged) {
		t.Errorf("Write = %v", err)
	}
	if got := readFile(t, root, smuCommand); got != "\x01\x00\x00\x00" {
		t.Errorf("command sent: %q", got)
	}
}

// A command must never run with the arguments of an earlier one.
func TestTempLimitWriteSendsArgumentsFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root := smuRoot(t, 100)
		if err := os.Remove(root.path(smuArgs)); err != nil {
			t.Fatal(err)
		}
		if err := (TempLimit{root}).Write(65); err == nil {
			t.Error("Write succeeded without its argument")
		}
		if got := readFile(t, root, smuCommand); got != "\x01\x00\x00\x00" {
			t.Errorf("command sent: %q", got)
		}
	})
}
