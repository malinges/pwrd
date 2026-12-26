// SPDX-License-Identifier: GPL-3.0-or-later

package logind

import (
	"context"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/malinges/pwrd/internal/bus/bustest"
)

func TestWatchResume(t *testing.T) {
	addr := bustest.Start(t)
	login1, conn := bustest.Connect(t, addr), bustest.Connect(t, addr)
	if _, err := login1.RequestName("org.freedesktop.login1", dbus.NameFlagDoNotQueue); err != nil {
		t.Fatal(err)
	}
	emit := func(member string, args ...any) {
		t.Helper()
		if err := login1.Emit("/org/freedesktop/login1", manager+"."+member, args...); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	notified := make(chan struct{}, 16)
	done := make(chan error, 1)
	go func() {
		done <- WatchResume(ctx, conn, func() { notified <- struct{}{} })
	}()

	// Until the watch is live a signal is lost, so wake up until one is seen.
	deadline := time.After(10 * time.Second)
	for live := false; !live; {
		emit(prepareForSleep, false)
		select {
		case <-notified:
			live = true
		case <-time.After(20 * time.Millisecond):
		case <-deadline:
			t.Fatal("no notification on resume")
		}
	}
	// Let the other ones sent meanwhile arrive.
	for quiet := false; !quiet; {
		select {
		case <-notified:
		case <-time.After(200 * time.Millisecond):
			quiet = true
		}
	}
	emit(prepareForSleep, true)
	emit("PrepareForShutdown", false)
	emit(prepareForSleep, false)
	select {
	case <-notified:
	case <-time.After(10 * time.Second):
		t.Fatal("no notification on resume")
	}
	select {
	case <-notified:
		t.Error("notified for something else than a resume")
	case <-time.After(50 * time.Millisecond):
	}

	cancel()
	if err := <-done; err != nil {
		t.Errorf("WatchResume = %v", err)
	}
}
