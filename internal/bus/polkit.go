// SPDX-License-Identifier: GPL-3.0-or-later

package bus

import (
	"context"
	"time"

	"github.com/godbus/dbus/v5"
)

// polkitTimeout bounds one authorization check.
const polkitTimeout = 25 * time.Second

// Authorizer checks polkit actions for D-Bus callers.
type Authorizer interface {
	// Check returns nil if sender may perform action, and an AccessDenied
	// error otherwise, including when polkit can't be reached.
	Check(ctx context.Context, sender dbus.Sender, action string) *dbus.Error
}

// Polkit asks org.freedesktop.PolicyKit1 on conn.
type Polkit struct{ Conn *dbus.Conn }

type polkitSubject struct {
	Kind    string
	Details map[string]dbus.Variant
}

// Check calls CheckAuthorization for the caller's bus name, without user
// interaction, as ppd does.
func (p Polkit) Check(ctx context.Context, sender dbus.Sender, action string) *dbus.Error {
	ctx, cancel := context.WithTimeout(ctx, polkitTimeout)
	defer cancel()
	subject := polkitSubject{Kind: "system-bus-name", Details: map[string]dbus.Variant{"name": dbus.MakeVariant(string(sender))}}
	// The reply is one struct, (bba{ss}).
	var result struct {
		Authorized, Challenge bool
		Details               map[string]string
	}
	obj := p.Conn.Object("org.freedesktop.PolicyKit1", "/org/freedesktop/PolicyKit1/Authority")
	err := obj.CallWithContext(ctx, "org.freedesktop.PolicyKit1.Authority.CheckAuthorization", 0,
		subject, action, map[string]string{}, uint32(0), "").Store(&result)
	if err != nil {
		return Errorf(ErrAccessDenied, "Not Authorized: %v", err)
	}
	if !result.Authorized {
		return Errorf(ErrAccessDenied, "Not Authorized: %s", action)
	}
	return nil
}
