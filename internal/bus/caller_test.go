// SPDX-License-Identifier: GPL-3.0-or-later

package bus_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/godbus/dbus/v5"

	"github.com/malinges/pwrd/internal/bus"
	"github.com/malinges/pwrd/internal/bus/bustest"
)

func TestCallerName(t *testing.T) {
	addr := bustest.Start(t)
	server, client := bustest.Connect(t, addr), bustest.Connect(t, addr)
	comm, err := os.ReadFile("/proc/self/comm")
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("%s[%d]", strings.TrimSpace(string(comm)), os.Getpid())
	if got := bus.CallerName(context.Background(), server, dbus.Sender(client.Names()[0])); got != want {
		t.Errorf("Client = %q, want %q", got, want)
	}
	if got := bus.CallerName(context.Background(), server, ":1.9999"); got != ":1.9999" {
		t.Errorf("Client of a vanished sender = %q, want its unique name", got)
	}
}
