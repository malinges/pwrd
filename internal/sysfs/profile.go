// SPDX-License-Identifier: GPL-3.0-or-later

package sysfs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/malinges/pwrd/internal/core"
)

const (
	// legacyProfile is the profile file pwrd reads and writes: a fixed,
	// hardware-independent path.
	legacyProfile = "sys/firmware/acpi/platform_profile"
	// classProfiles are the per-handler files the kernel notifies on.
	classProfiles = "sys/class/platform-profile/*/profile"
)

// Profile is the platform profile sensor and writer.
type Profile struct {
	Root Root
	Log  *slog.Logger
}

// Read returns the selected platform profile.
func (p Profile) Read() (core.Profile, error) {
	v, err := p.Root.readValue(legacyProfile)
	if err != nil {
		return 0, err
	}
	return core.ParseProfile(v)
}

// Write selects a platform profile.
func (p Profile) Write(v core.Profile) error {
	return p.Root.writeValue(legacyProfile, v.String())
}

// Subscribe watches the platform-profile class files with inotify. The kernel
// signals every change there (sysfs_notify), whether from Fn+Q or a writer.
func (p Profile) Subscribe(ctx context.Context, notify func()) error {
	paths, err := filepath.Glob(p.Root.path(classProfiles))
	if err != nil {
		return err
	}
	if len(paths) == 0 {
		return fmt.Errorf("no platform profile handler under %s", p.Root.path("sys/class/platform-profile"))
	}
	return watch(ctx, p.Log, paths, notify)
}

// watch starts an inotify watch for modifications of paths and calls notify
// for every batch of events until ctx is done. The watches are in place when
// it returns.
func watch(ctx context.Context, log *slog.Logger, paths []string, notify func()) error {
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		return fmt.Errorf("inotify: %w", err)
	}
	// Non-blocking, so the runtime poller owns it and Close unblocks Read.
	f := os.NewFile(uintptr(fd), "inotify")
	for _, path := range paths {
		if _, err := unix.InotifyAddWatch(fd, path, unix.IN_MODIFY); err != nil {
			f.Close()
			return fmt.Errorf("inotify watch %s: %w", path, err)
		}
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
				if !errors.Is(err, os.ErrClosed) {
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
