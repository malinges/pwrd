// SPDX-License-Identifier: GPL-3.0-or-later

// Command pwrctl controls pwrd over D-Bus.
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/malinges/pwrd/internal/api"
	"github.com/malinges/pwrd/internal/config"
)

const usage = `usage: pwrctl [<command>]

commands:
  status                     show the profile, power source and CPU settings
                             (the default)
  set <profile>              select low-power, balanced, performance, max-power or custom
  override                   show the override
  override <key=value>...    set temporary CPU settings (governor, epp, boost,
                             min_freq, max_freq) until the next profile or
                             power source change
  override clear             remove them
  config                     print the config
  config resolve             print the CPU settings of each profile on each
                             power source, and where each one comes from
  config edit                edit the config in $VISUAL or $EDITOR; it is
                             validated before it is saved
  doctor                     check that the system is set up for pwrd: units,
                             bus names, charger detection, CPU control, config
  monitor                    print pwrd's state, then each change as it
                             happens, until stopped
  notify                     show a desktop notification when the firmware
                             refuses a charger or charger detection degrades;
                             runs until stopped (for the pwrd-notify user
                             service)
  help                       show this help
`

func main() {
	cmd, err := parseCommand(os.Args[1:])
	if err != nil {
		fail(err)
	}
	if cmd == nil {
		fmt.Print(usage)
		return
	}
	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		fail(err)
	}
	defer conn.Close()
	if err := cmd(newClient(conn, os.Stdin, os.Stdout, os.Stderr)); err != nil {
		fail(err)
	}
}

func fail(err error) {
	if errors.Is(err, errUsage) {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	fmt.Fprintln(safeWriter{os.Stderr}, "pwrctl:", err)
	os.Exit(1)
}

var errUsage = errors.New("usage")

type client struct {
	conn   *dbus.Conn
	obj    dbus.BusObject
	stdin  *bufio.Reader
	stdout io.Writer
	stderr io.Writer
	// editor overrides $VISUAL and $EDITOR, for tests.
	editor func(path string) error
	// notifier overrides the desktop notification, for tests.
	notifier func(note) error
}

// newClient talks to pwrd over conn. What it prints goes through safeWriter,
// since parts of it come from pwrd's clients.
func newClient(conn *dbus.Conn, stdin io.Reader, stdout, stderr io.Writer) client {
	return client{conn: conn, obj: conn.Object(api.Name, api.Path), stdin: bufio.NewReader(stdin),
		stdout: safeWriter{stdout}, stderr: safeWriter{stderr}}
}

// parseCommand returns what to run for args; nil means to print the usage,
// which needs no bus.
func parseCommand(args []string) (func(client) error, error) {
	if len(args) == 0 {
		return client.status, nil
	}
	switch cmd, rest := args[0], args[1:]; {
	case cmd == "notify" && len(rest) == 0:
		return client.notify, nil
	case cmd == "monitor" && len(rest) == 0:
		return client.monitor, nil
	case cmd == "doctor" && len(rest) == 0:
		return client.doctor, nil
	case cmd == "help" && len(rest) == 0:
		return nil, nil
	case cmd == "status" && len(rest) == 0:
		return client.status, nil
	case cmd == "set" && len(rest) == 1:
		return func(c client) error { return c.call("SetProfile", rest[0]).Err }, nil
	case cmd == "override" && len(rest) == 0:
		return client.showOverride, nil
	case cmd == "override" && len(rest) == 1 && rest[0] == "clear":
		return func(c client) error { return c.call("ClearOverride").Err }, nil
	case cmd == "override":
		settings, err := parseOverride(rest)
		if err != nil {
			return nil, err
		}
		return func(c client) error { return c.call("SetOverride", settings).Err }, nil
	case cmd == "config" && len(rest) == 0:
		return client.showConfig, nil
	case cmd == "config" && len(rest) == 1 && rest[0] == "resolve":
		return client.showResolved, nil
	case cmd == "config" && len(rest) == 1 && rest[0] == "edit":
		return client.editConfig, nil
	}
	return nil, errUsage
}

// callTimeout bounds every D-Bus call, so a hung pwrd, systemd or
// notification server can't hang pwrctl. It is the usual bus default.
const callTimeout = 25 * time.Second

// call calls method on obj, giving up after callTimeout or when ctx is done.
func call(ctx context.Context, obj dbus.BusObject, method string, args ...any) *dbus.Call {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel() // CallWithContext has waited for the reply
	return obj.CallWithContext(ctx, method, 0, args...)
}

// call calls one of pwrd's methods, for a command run once.
func (c client) call(method string, args ...any) *dbus.Call {
	return call(context.Background(), c.obj, api.Iface+"."+method, args...)
}

// parseOverride turns key=value arguments into the override dictionary;
// boost takes true or false, every other key a string.
func parseOverride(args []string) (map[string]dbus.Variant, error) {
	out := map[string]dbus.Variant{}
	for _, a := range args {
		k, v, ok := strings.Cut(a, "=")
		if !ok || k == "" {
			return nil, fmt.Errorf("%q: want key=value", a)
		}
		if k == "boost" {
			switch v {
			case "true", "on", "1":
				out[k] = dbus.MakeVariant(true)
			case "false", "off", "0":
				out[k] = dbus.MakeVariant(false)
			default:
				return nil, fmt.Errorf("boost=%s: want true or false", v)
			}
			continue
		}
		out[k] = dbus.MakeVariant(v)
	}
	return out, nil
}

func (c client) props(ctx context.Context) (map[string]dbus.Variant, error) {
	var props map[string]dbus.Variant
	err := call(ctx, c.obj, "org.freedesktop.DBus.Properties.GetAll", api.Iface).Store(&props)
	return props, err
}

// prop returns property k, or the zero value when pwrd doesn't have it: pwrd
// may be an older build than pwrctl.
func prop[T any](props map[string]dbus.Variant, k string) T {
	v, _ := props[k].Value().(T)
	return v
}

// overrideText describes the override, and false if there is none.
func overrideText(props map[string]dbus.Variant) (string, bool) {
	o := prop[map[string]dbus.Variant](props, "Override")
	if len(o) == 0 {
		return "", false
	}
	state := "active"
	if !prop[bool](props, "OverrideActive") {
		state = "suspended by a hold"
	}
	return fmt.Sprintf("%s (%s)", formatSettings(o), state), true
}

func (c client) showOverride() error {
	props, err := c.props(context.Background())
	if err != nil {
		return err
	}
	text, ok := overrideText(props)
	if !ok {
		text = "none"
	}
	_, err = fmt.Fprintln(c.stdout, text)
	return err
}

func (c client) status() error {
	props, err := c.props(context.Background())
	if err != nil {
		return err
	}
	writeStatus(c.stdout, props)
	return nil
}

// writeStatus renders pwrd's properties for people.
func writeStatus(w io.Writer, props map[string]dbus.Variant) {
	s := func(k string) string { return prop[string](props, k) }
	fmt.Fprintf(w, "profile:   %s (selected %s %s)\n", s("PlatformProfile"), s("SelectedProfile"),
		causeText(prop[map[string]dbus.Variant](props, "SelectionCause")))
	fmt.Fprintf(w, "available: %s\n", strings.Join(prop[[]string](props, "AvailableProfiles"), ", "))
	fmt.Fprintf(w, "source:    %s (detected by %s)\n", sourceText(props), detectionText(props))
	fmt.Fprintf(w, "cpu:       %s\n", cpuText(props))
	if o, ok := overrideText(props); ok {
		fmt.Fprintf(w, "override:  %s\n", o)
	}
	for _, h := range prop[[]map[string]dbus.Variant](props, "Holds") {
		fmt.Fprintf(w, "hold:      %s\n", holdText(h))
	}
	if e := s("LastError"); e != "" {
		fmt.Fprintf(w, "error:     %s\n", e)
	}
}

// sourceText describes the power source, the adapter's wattage and a
// refused charger.
func sourceText(props map[string]dbus.Variant) string {
	source := prop[string](props, "PowerSource")
	if watts := prop[uint32](props, "AdapterWatts"); watts > 0 {
		source += fmt.Sprintf(", %d W", watts)
	}
	if prop[bool](props, "ChargerRefused") {
		source += ", charger refused as too weak"
	}
	return source
}

// detectionText says how the power source is detected, and why when it
// falls back.
func detectionText(props map[string]dbus.Variant) string {
	detection := prop[string](props, "PowerSourceDetection")
	if detection != "ec" {
		detection += ": " + prop[string](props, "PowerSourceDetectionReason")
	}
	return detection
}

// cpuText describes the CPU settings, and why they aren't applied if so.
func cpuText(props map[string]dbus.Variant) string {
	cpu := formatSettings(prop[map[string]dbus.Variant](props, "Cpu"))
	if why := prop[string](props, "CpuNotManaged"); why != "" {
		cpu += " (not applied: " + why + ")"
	}
	return cpu
}

func holdText(h map[string]dbus.Variant) string {
	return fmt.Sprintf("%v by %v (%v)", h["Profile"].Value(), h["ApplicationId"].Value(), h["Reason"].Value())
}

// causeText says what made the selection, from SelectionCause.
func causeText(c map[string]dbus.Variant) string {
	switch kind := c["Kind"].Value(); kind {
	case nil:
		return "by an unknown cause"
	case "startup":
		return "when pwrd started, as the firmware had it"
	case "remembered":
		return "as remembered for the power source"
	case "external":
		return "by Fn+Q or another program"
	case "call":
		return fmt.Sprintf("by %v through %v", c["Client"].Value(), c["Interface"].Value())
	default:
		return fmt.Sprintf("by %v", kind)
	}
}

func formatSettings(d map[string]dbus.Variant) string {
	var parts []string
	for _, k := range []string{"governor", "epp", "boost", "min_freq", "max_freq"} {
		if v, ok := d[k]; ok {
			parts = append(parts, fmt.Sprintf("%s=%v", k, v.Value()))
		}
	}
	return strings.Join(parts, " ")
}

func (c client) getConfig() (text, rev string, err error) {
	err = c.call("GetConfig").Store(&text, &rev)
	return text, rev, err
}

func (c client) showConfig() error {
	text, _, err := c.getConfig()
	if err != nil {
		return err
	}
	_, err = fmt.Fprint(c.stdout, text)
	return err
}

// showResolved parses the daemon's config with the daemon's own code, so it
// resolves exactly as pwrd does.
func (c client) showResolved() error {
	text, _, err := c.getConfig()
	if err != nil {
		return err
	}
	cfg, err := config.Parse([]byte(text))
	if err != nil {
		return fmt.Errorf("pwrd's config: %w", err)
	}
	_, err = c.stdout.Write(config.FormatResolved(cfg))
	return err
}

// editConfig opens the config in an editor and submits it, offering to edit
// again while it doesn't validate. The text is sent as is, so comments stay.
func (c client) editConfig() error {
	text, rev, err := c.getConfig()
	if err != nil {
		return err
	}
	f, err := os.CreateTemp("", "pwrd-*.toml")
	if err != nil {
		return err
	}
	path := f.Name()
	_, werr := f.WriteString(text)
	if err := errors.Join(werr, f.Close()); err != nil {
		os.Remove(path)
		return err
	}
	for {
		if err := c.edit(path); err != nil {
			return fmt.Errorf("editor: %w (your edit is in %s)", err, path)
		}
		edited, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if string(edited) == text {
			os.Remove(path)
			fmt.Fprintln(c.stderr, "pwrctl: no changes")
			return nil
		}
		err = c.call("ReplaceConfig", string(edited), rev).Err
		var de dbus.Error
		errors.As(err, &de)
		switch {
		case err == nil:
			os.Remove(path)
			return nil
		case de.Name == api.ErrNotApplied:
			os.Remove(path)
			return fmt.Errorf("config saved: %w", err)
		case de.Name != api.ErrInvalidConfig:
			return fmt.Errorf("%w (your edit is in %s)", err, path)
		}
		fmt.Fprintf(c.stderr, "pwrctl: the config is invalid:\n%s\n", strings.Join(errorBody(de), "\n"))
		if !c.confirm("Edit again? [Y/n] ") {
			return fmt.Errorf("config not changed (your edit is in %s)", path)
		}
	}
}

func errorBody(e dbus.Error) []string {
	var out []string
	for _, v := range e.Body {
		out = append(out, fmt.Sprint(v))
	}
	return out
}

func (c client) confirm(prompt string) bool {
	fmt.Fprint(c.stderr, prompt)
	line, err := c.stdin.ReadString('\n')
	if err != nil && line == "" {
		return false
	}
	answer := strings.ToLower(strings.TrimSpace(line))
	return answer == "" || slices.Contains([]string{"y", "yes"}, answer)
}

func (c client) edit(path string) error {
	if c.editor != nil {
		return c.editor(path)
	}
	editor := os.Getenv("VISUAL")
	if editor == "" {
		editor = os.Getenv("EDITOR")
	}
	if editor == "" {
		editor = "vi"
	}
	// Like git and sudoedit: the variable may carry arguments.
	cmd := exec.Command("sh", "-c", editor+` "$1"`, "sh", path)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}
