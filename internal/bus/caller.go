// SPDX-License-Identifier: GPL-3.0-or-later

package bus

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/godbus/dbus/v5"
)

// CallerName describes the program behind sender for people, as "name[pid]",
// the journal's form. It asks the bus for the PID while the call is being
// handled, so the caller still exists; the name comes from /proc. When either
// can't be read, it says what is known: "pid N", or the unique bus name.
func CallerName(ctx context.Context, conn *dbus.Conn, sender dbus.Sender) string {
	var pid uint32
	if err := conn.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.GetConnectionUnixProcessID", 0, string(sender)).Store(&pid); err != nil {
		return string(sender)
	}
	comm, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
	if err != nil {
		return fmt.Sprintf("pid %d", pid)
	}
	return fmt.Sprintf("%s[%d]", strings.TrimSuffix(string(comm), "\n"), pid)
}
