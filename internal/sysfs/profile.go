// SPDX-License-Identifier: GPL-3.0-or-later

package sysfs

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/malinges/pwrd/internal/core"
)

// profileHandlers holds one directory per platform profile handler.
const profileHandlers = "sys/class/platform-profile"

// Profile is the platform profile sensor and writer. It reads, writes and
// watches the one handler's class file, not the legacy
// /sys/firmware/acpi/platform_profile: since Linux 6.14 that file writes to
// every handler and so refuses "custom", which only means something to one
// handler. Build it with NewProfile.
type Profile struct {
	root Root
	log  *slog.Logger
	file string // relative to root
}

// NewProfile finds the platform profile handler. There must be exactly one:
// pwrd's rules are the firmware's, so a second handler would be guesswork.
func NewProfile(root Root, log *slog.Logger) (Profile, error) {
	entries, err := os.ReadDir(root.path(profileHandlers))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Profile{}, err
	}
	if len(entries) != 1 {
		names := make([]string, len(entries))
		for i, e := range entries {
			names[i] = e.Name()
		}
		return Profile{}, fmt.Errorf("want exactly one platform profile handler under %s, found %d %v",
			root.path(profileHandlers), len(entries), names)
	}
	return Profile{root: root, log: log, file: filepath.Join(profileHandlers, entries[0].Name(), "profile")}, nil
}

// Read returns the selected platform profile.
func (p Profile) Read() (core.Profile, error) {
	v, err := p.root.readValue(p.file)
	if err != nil {
		return 0, err
	}
	return core.ParseProfile(v)
}

// Write selects a platform profile.
func (p Profile) Write(v core.Profile) error {
	return p.root.writeValue(p.file, v.String())
}

// Subscribe watches the profile file with inotify. The kernel signals every
// change there (sysfs_notify), whether from Fn+Q or a writer.
func (p Profile) Subscribe(ctx context.Context, notify func()) error {
	return watch(ctx, p.log, p.root.path(p.file), notify)
}

// watch starts an inotify watch for modifications of path and calls notify
// for every batch of events until ctx is done. The watch is in place when it
// returns.
func watch(ctx context.Context, log *slog.Logger, path string, notify func()) error {
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		return fmt.Errorf("inotify: %w", err)
	}
	// Non-blocking, so the runtime poller owns it and Close unblocks Read.
	f := os.NewFile(uintptr(fd), "inotify")
	if _, err := unix.InotifyAddWatch(fd, path, unix.IN_MODIFY); err != nil {
		f.Close()
		return fmt.Errorf("inotify watch %s: %w", path, err)
	}
	go func() {
		<-ctx.Done()
		f.Close()
	}()
	go func() {
		buf := make([]byte, 4096)
		for {
			// Event contents don't matter: any event means "read again".
			if _, err := f.Read(buf); err != nil {
				if ctx.Err() == nil {
					log.Error("platform profile watch failed; relying on the periodic resync", "err", err)
					notify()
				}
				return
			}
			notify()
		}
	}()
	return nil
}
