// SPDX-License-Identifier: GPL-3.0-or-later

// Package bustest runs a private dbus-daemon for tests, with a mock polkit.
package bustest

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/godbus/dbus/v5"
)

const config = `<!DOCTYPE busconfig PUBLIC "-//freedesktop//DTD D-Bus Bus Configuration 1.0//EN"
 "http://www.freedesktop.org/standards/dbus/1.0/busconfig.dtd">
<busconfig>
  <type>system</type>
  <listen>unix:path=%SOCKET%</listen>
  <auth>EXTERNAL</auth>
  <policy context="default">
    <allow send_destination="*" eavesdrop="true"/>
    <allow eavesdrop="true"/>
    <allow own="*"/>
  </policy>
</busconfig>
`

// Start runs a dbus-daemon for the test and returns its address. The test is
// skipped when dbus-daemon is not installed.
func Start(t testing.TB) string {
	t.Helper()
	daemon, err := exec.LookPath("dbus-daemon")
	if err != nil {
		t.Skip("dbus-daemon not installed")
	}
	dir := t.TempDir()
	sock := filepath.Join(dir, "bus")
	cfg := filepath.Join(dir, "bus.conf")
	if err := os.WriteFile(cfg, []byte(strings.ReplaceAll(config, "%SOCKET%", sock)), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(daemon, "--config-file="+cfg, "--nofork", "--print-address=1")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	addr, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatalf("dbus-daemon: %v", err)
	}
	return strings.TrimSpace(addr)
}

// Connect opens a new connection to the private bus.
func Connect(t testing.TB, addr string) *dbus.Conn {
	t.Helper()
	conn, err := dbus.Connect(addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// Polkit is a mock org.freedesktop.PolicyKit1 authority that authorizes the
// actions in its allow set.
type Polkit struct {
	mu      sync.Mutex
	allowed map[string]bool
	checks  []string
}

// StartPolkit exports a mock polkit on the bus, allowing every action until
// told otherwise.
func StartPolkit(t testing.TB, addr string) *Polkit {
	t.Helper()
	conn := Connect(t, addr)
	p := &Polkit{}
	if err := conn.Export(p, "/org/freedesktop/PolicyKit1/Authority", "org.freedesktop.PolicyKit1.Authority"); err != nil {
		t.Fatal(err)
	}
	if reply, err := conn.RequestName("org.freedesktop.PolicyKit1", dbus.NameFlagDoNotQueue); err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		t.Fatalf("own polkit name: %v %v", reply, err)
	}
	return p
}

// Allow sets the authorized actions; nil means every action.
func (p *Polkit) Allow(actions ...string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.allowed = map[string]bool{}
	for _, a := range actions {
		p.allowed[a] = true
	}
}

// Checks returns the actions checked so far.
func (p *Polkit) Checks() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.checks...)
}

type subject struct {
	Kind    string
	Details map[string]dbus.Variant
}

// AuthorizationResult is polkit's (bba{ss}) reply.
type AuthorizationResult struct {
	IsAuthorized, IsChallenge bool
	Details                   map[string]string
}

// CheckAuthorization implements the polkit method.
func (p *Polkit) CheckAuthorization(_ subject, action string, _ map[string]string, _ uint32, _ string) (AuthorizationResult, *dbus.Error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.checks = append(p.checks, action)
	ok := p.allowed == nil || p.allowed[action]
	return AuthorizationResult{IsAuthorized: ok, Details: map[string]string{}}, nil
}

// Signals subscribes conn to every signal and returns the channel.
func Signals(t testing.TB, conn *dbus.Conn) chan *dbus.Signal {
	t.Helper()
	if err := conn.AddMatchSignalContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	ch := make(chan *dbus.Signal, 256)
	conn.Signal(ch)
	return ch
}
