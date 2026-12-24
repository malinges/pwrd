// SPDX-License-Identifier: GPL-3.0-or-later

// Package uevent listens to kernel uevents on a NETLINK_KOBJECT_UEVENT socket.
package uevent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"

	"golang.org/x/sys/unix"
)

// kernelGroup is the multicast group of uevents sent by the kernel itself
// (group 2 carries udev's rebroadcasts, which pwrd doesn't need).
const kernelGroup = 1

// Event is a parsed kernel uevent.
type Event struct {
	Action    string
	DevPath   string
	Subsystem string
	Env       map[string]string
}

// Parse decodes one kernel uevent datagram: "action@devpath" followed by
// NUL-separated KEY=VALUE pairs. It rejects anything else, including udev's
// "libudev" messages.
func Parse(msg []byte) (Event, error) {
	fields := bytes.Split(bytes.TrimRight(msg, "\x00"), []byte{0})
	action, devpath, ok := bytes.Cut(fields[0], []byte("@"))
	if !ok || len(action) == 0 || len(devpath) == 0 {
		return Event{}, fmt.Errorf("not a kernel uevent header: %q", fields[0])
	}
	ev := Event{Env: make(map[string]string, len(fields)-1)}
	for _, f := range fields[1:] {
		k, v, ok := bytes.Cut(f, []byte("="))
		if !ok || len(k) == 0 {
			return Event{}, fmt.Errorf("malformed uevent field %q", f)
		}
		ev.Env[string(k)] = string(v)
	}
	ev.Action, ev.DevPath, ev.Subsystem = ev.Env["ACTION"], ev.Env["DEVPATH"], ev.Env["SUBSYSTEM"]
	if ev.Action != string(action) || ev.DevPath != string(devpath) {
		return Event{}, fmt.Errorf("uevent header %q disagrees with its fields", fields[0])
	}
	return ev, nil
}

// Subscribe opens the uevent socket and calls notify for every uevent of the
// given subsystem until ctx is done. The socket is bound when it returns.
// If the kernel drops events because the socket buffer overflowed, notify is
// called too: whatever was lost, the state must be read again.
func Subscribe(ctx context.Context, log *slog.Logger, subsystem string, notify func()) error {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, unix.NETLINK_KOBJECT_UEVENT)
	if err != nil {
		return fmt.Errorf("uevent socket: %w", err)
	}
	// A larger buffer absorbs the bursts of a USB-C negotiation. Without
	// CAP_NET_ADMIN the kernel caps it at net.core.rmem_max; that's fine.
	_ = unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_RCVBUF, 1<<20)
	if err := unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK, Groups: kernelGroup}); err != nil {
		unix.Close(fd)
		return fmt.Errorf("uevent bind: %w", err)
	}
	f := os.NewFile(uintptr(fd), "uevent")
	rc, err := f.SyscallConn()
	if err != nil {
		f.Close()
		return err
	}
	go func() {
		<-ctx.Done()
		f.Close()
	}()
	go listen(ctx, log, subsystem, func(buf []byte) (int, error) { return recv(rc, buf) }, notify)
	return nil
}

func listen(ctx context.Context, log *slog.Logger, subsystem string, recv func([]byte) (int, error), notify func()) {
	buf := make([]byte, 16<<10)
	for {
		n, err := recv(buf)
		switch {
		case errors.Is(err, unix.ENOBUFS):
			log.Warn("uevents dropped by the kernel; reading the state again")
			notify()
			continue
		case ctx.Err() != nil:
			return // closed because the watch was cancelled
		case err != nil:
			log.Error("uevent socket failed; relying on the periodic resync", "err", err)
			notify()
			return
		}
		if ev, err := Parse(buf[:n]); err == nil && ev.Subsystem == subsystem {
			notify()
		}
	}
}

// recv reads one datagram through the runtime poller, so Close interrupts it.
func recv(rc interface {
	Read(func(fd uintptr) bool) error
}, buf []byte) (int, error) {
	var n int
	var rerr error
	err := rc.Read(func(fd uintptr) bool {
		n, _, rerr = unix.Recvfrom(int(fd), buf, 0)
		return rerr != unix.EAGAIN
	})
	if err != nil {
		return 0, err
	}
	return n, rerr
}
