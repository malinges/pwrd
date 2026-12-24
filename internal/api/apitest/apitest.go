// SPDX-License-Identifier: GPL-3.0-or-later

// Package apitest serves pwrd's D-Bus interface on a private bus, for the
// tests of its clients.
package apitest

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/godbus/dbus/v5"

	"github.com/malinges/pwrd/internal/api"
	"github.com/malinges/pwrd/internal/bus"
	"github.com/malinges/pwrd/internal/bus/bustest"
	"github.com/malinges/pwrd/internal/core"
	"github.com/malinges/pwrd/internal/engine/enginetest"
)

// Start serves the API of an engine on fake hardware, balanced on the
// slim-tip charger, and returns the bus's address and the engine's rig.
func Start(t *testing.T) (addr string, rig *enginetest.Rig) {
	t.Helper()
	addr = bustest.Start(t)
	bustest.StartPolkit(t, addr)
	rig = enginetest.New(t, core.Balanced, core.SlimTip, core.Memory{})
	rig.Start()
	server := bustest.Connect(t, addr)
	a, err := api.Export(server, rig.Engine, bus.Polkit{Conn: server}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	// Emits PropertiesChanged, as cmd/pwrd runs it.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx, rig.Feed) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("api: %v", err)
		}
	})
	if _, err := server.RequestName(api.Name, dbus.NameFlagDoNotQueue); err != nil {
		t.Fatal(err)
	}
	return addr, rig
}
