// SPDX-License-Identifier: GPL-3.0-or-later

package uevent

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestParseGolden(t *testing.T) {
	for _, tt := range []struct{ file, devpath, online string }{
		{"adp0-change.bin", "/devices/platform/ACPI0003:00/power_supply/ADP0", "1"},
		{"ucsi-online.bin", "/devices/platform/USBC000:00/power_supply/ucsi-source-psy-USBC000:001", "1"},
	} {
		msg, err := os.ReadFile("testdata/" + tt.file)
		if err != nil {
			t.Fatal(err)
		}
		ev, err := Parse(msg)
		if err != nil {
			t.Fatalf("%s: %v", tt.file, err)
		}
		if ev.Action != "change" || ev.Subsystem != "power_supply" || ev.DevPath != tt.devpath || ev.Env["POWER_SUPPLY_ONLINE"] != tt.online {
			t.Errorf("%s: %+v", tt.file, ev)
		}
	}
}

func TestParseRejects(t *testing.T) {
	udev, _ := os.ReadFile("testdata/libudev.bin")
	for name, msg := range map[string][]byte{
		"libudev":         udev,
		"empty":           nil,
		"no field value":  []byte("add@/x\x00ACTION=add\x00DEVPATH=/x\x00JUNK\x00"),
		"header mismatch": []byte("add@/x\x00ACTION=remove\x00DEVPATH=/x\x00"),
		"no devpath":      []byte("add@\x00ACTION=add\x00"),
	} {
		if _, err := Parse(msg); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func FuzzParse(f *testing.F) {
	for _, name := range []string{"adp0-change.bin", "ucsi-online.bin", "libudev.bin"} {
		b, _ := os.ReadFile("testdata/" + name)
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		ev, err := Parse(b)
		if err == nil && (ev.Action == "" || ev.DevPath == "") {
			t.Fatalf("accepted event without action or devpath: %+v", ev)
		}
	})
}

// Only the subsystem's events and lost events notify; a dead socket does once.
func TestListen(t *testing.T) {
	power, err := os.ReadFile("testdata/adp0-change.bin")
	if err != nil {
		t.Fatal(err)
	}
	other := []byte("add@/x\x00ACTION=add\x00DEVPATH=/x\x00SUBSYSTEM=usb\x00")
	for _, tt := range []struct {
		name string
		msg  []byte
		err  error
		want int // notifications, the final failure's included
	}{
		{"power_supply", power, nil, 2},
		{"other subsystem", other, nil, 1},
		{"malformed", []byte("junk"), nil, 1},
		{"overflow", nil, unix.ENOBUFS, 2},
	} {
		calls, notified := 0, 0
		recv := func(buf []byte) (int, error) {
			if calls++; calls == 1 {
				return copy(buf, tt.msg), tt.err
			}
			return 0, unix.EBADF
		}
		listen(t.Context(), slog.New(slog.DiscardHandler), "power_supply", recv, func() { notified++ })
		if notified != tt.want {
			t.Errorf("%s: %d notifications, want %d", tt.name, notified, tt.want)
		}
	}
}

// Cancelling stops the reader, closes the socket and logs nothing.
func TestSubscribeStops(t *testing.T) {
	sockets := func() int {
		n := 0
		fds, _ := os.ReadDir("/proc/self/fd")
		for _, fd := range fds {
			if link, _ := os.Readlink("/proc/self/fd/" + fd.Name()); strings.HasPrefix(link, "socket:") {
				n++
			}
		}
		return n
	}
	var buf strings.Builder
	var mu sync.Mutex
	log := slog.New(slog.NewTextHandler(writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return buf.Write(p)
	}), nil))
	before := sockets()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := Subscribe(ctx, log, "power_supply", func() {}); err != nil {
		t.Skipf("no uevent socket here: %v", err)
	}
	if sockets() != before+1 {
		t.Fatal("no socket opened")
	}
	cancel()
	for deadline := time.Now().Add(5 * time.Second); sockets() != before; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("socket still open after cancel")
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if buf.Len() != 0 {
		t.Errorf("logged on cancel: %s", buf.String())
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
