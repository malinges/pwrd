// SPDX-License-Identifier: GPL-3.0-or-later

// Command pwrctl controls pwrd over D-Bus.
package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/godbus/dbus/v5"

	"github.com/malinges/pwrd/internal/api"
	"github.com/malinges/pwrd/internal/config"
)

const usage = `usage: pwrctl <command>

commands:
  status                     show the profile, power source and CPU settings
  set <profile>              select low-power, balanced, performance, max-power or custom
  override <key=value>...    set temporary CPU settings (governor, epp, boost,
                             min_freq, max_freq) until the next profile or
                             power source change
  override clear             remove them
  config show                print the config
  config show --resolved     print the CPU settings of each profile on each
                             power source, and where each one comes from
  config edit                edit the config in $VISUAL or $EDITOR; it is
                             validated before it is saved
`

func main() {
	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		fail(err)
	}
	defer conn.Close()
	c := client{obj: conn.Object(api.Name, api.Path), stdin: bufio.NewReader(os.Stdin), stdout: os.Stdout, stderr: os.Stderr}
	if err := c.run(os.Args[1:]); err != nil {
		fail(err)
	}
}

func fail(err error) {
	if errors.Is(err, errUsage) {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	fmt.Fprintln(os.Stderr, "pwrctl:", err)
	os.Exit(1)
}

var errUsage = errors.New("usage")

type client struct {
	obj    dbus.BusObject
	stdin  *bufio.Reader
	stdout io.Writer
	stderr io.Writer
	// editor overrides $VISUAL and $EDITOR, for tests.
	editor func(path string) error
}

func (c client) run(args []string) error {
	if len(args) == 0 {
		return errUsage
	}
	switch cmd, rest := args[0], args[1:]; {
	case cmd == "status" && len(rest) == 0:
		return c.status()
	case cmd == "set" && len(rest) == 1:
		return c.call("SetProfile", rest[0]).Err
	case cmd == "override" && len(rest) == 1 && rest[0] == "clear":
		return c.call("ClearOverride").Err
	case cmd == "override" && len(rest) > 0:
		settings, err := parseOverride(rest)
		if err != nil {
			return err
		}
		return c.call("SetOverride", settings).Err
	case cmd == "config" && len(rest) == 1 && rest[0] == "show":
		text, _, err := c.getConfig()
		if err == nil {
			fmt.Fprint(c.stdout, text)
		}
		return err
	case cmd == "config" && len(rest) == 2 && rest[0] == "show" && rest[1] == "--resolved":
		return c.showResolved()
	case cmd == "config" && len(rest) == 1 && rest[0] == "edit":
		return c.editConfig()
	}
	return errUsage
}

func (c client) call(method string, args ...any) *dbus.Call {
	return c.obj.Call(api.Iface+"."+method, 0, args...)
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

func (c client) status() error {
	var props map[string]dbus.Variant
	if err := c.obj.Call("org.freedesktop.DBus.Properties.GetAll", 0, api.Iface).Store(&props); err != nil {
		return err
	}
	s := func(k string) any { return props[k].Value() }
	w := c.stdout
	fmt.Fprintf(w, "profile:   %s (selected %s)\n", s("PlatformProfile"), s("SelectedProfile"))
	fmt.Fprintf(w, "available: %s\n", strings.Join(s("AvailableProfiles").([]string), ", "))
	source := fmt.Sprint(s("PowerSource"))
	if watts := s("AdapterWatts").(uint32); watts > 0 {
		source += fmt.Sprintf(", %d W", watts)
	}
	detection := fmt.Sprint(s("PowerSourceDetection"))
	if detection != "ec" {
		detection += ": " + fmt.Sprint(s("PowerSourceDetectionReason"))
	}
	fmt.Fprintf(w, "source:    %s (detected by %s)\n", source, detection)
	fmt.Fprintf(w, "cpu:       %s\n", formatSettings(s("Cpu").(map[string]dbus.Variant)))
	if o := s("Override").(map[string]dbus.Variant); len(o) > 0 {
		state := "active"
		if !s("OverrideActive").(bool) {
			state = "suspended by a hold"
		}
		fmt.Fprintf(w, "override:  %s (%s)\n", formatSettings(o), state)
	}
	for _, h := range s("Holds").([]map[string]dbus.Variant) {
		fmt.Fprintf(w, "hold:      %v by %v (%v)\n", h["Profile"].Value(), h["ApplicationId"].Value(), h["Reason"].Value())
	}
	if e := s("LastError").(string); e != "" {
		fmt.Fprintf(w, "error:     %s\n", e)
	}
	return nil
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
		if err == nil || !errors.As(err, &de) || de.Name != api.ErrInvalidConfig {
			if err != nil {
				return fmt.Errorf("%w (your edit is in %s)", err, path)
			}
			os.Remove(path)
			return nil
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
