// SPDX-License-Identifier: GPL-3.0-or-later

package apiclient

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/malinges/pwrd/internal/bus/bustest"
)

// stall is a method that doesn't answer until the test ends.
type stall chan struct{}

func (s stall) Wait() *dbus.Error { <-s; return nil }

// A call gives up when its context does.
func TestCallGivesUp(t *testing.T) {
	conn := bustest.Connect(t, bustest.Start(t))
	s := make(stall)
	t.Cleanup(func() { close(s) })
	if err := conn.Export(s, "/stall", "org.example.Stall"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err := Call(ctx, conn.Object(conn.Names()[0], "/stall"), "org.example.Stall.Wait").Err
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want the deadline", err)
	}
}
