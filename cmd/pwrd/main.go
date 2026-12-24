// SPDX-License-Identifier: GPL-3.0-or-later

// Command pwrd is the power control daemon. It wires the adapters to the
// engine and serves the D-Bus APIs; see docs/design.md.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"

	"github.com/godbus/dbus/v5"
	slogjournal "github.com/systemd/slog-journal"

	"github.com/malinges/pwrd/internal/api"
	"github.com/malinges/pwrd/internal/bus"
	"github.com/malinges/pwrd/internal/config"
	"github.com/malinges/pwrd/internal/engine"
	"github.com/malinges/pwrd/internal/mirror"
	"github.com/malinges/pwrd/internal/power"
	"github.com/malinges/pwrd/internal/store"
	"github.com/malinges/pwrd/internal/sysfs"
)

// options are the paths pwrd uses. The flags exist for tests and
// development; the defaults are the FHS paths the systemd unit grants.
type options struct {
	root, config, state string
}

func main() {
	var opts options
	flag.StringVar(&opts.root, "root", "/", "filesystem root for sysfs and debugfs")
	flag.StringVar(&opts.config, "config", store.DefaultConfigPath, "config file")
	flag.StringVar(&opts.state, "state", store.DefaultStatePath, "state file")
	flag.Parse()
	log := newLogger()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if err := run(ctx, log, opts); err != nil {
		log.Error("pwrd failed", "err", err)
		os.Exit(1)
	}
}

// newLogger logs to the journal when started by systemd, to stderr otherwise.
func newLogger() *slog.Logger {
	if os.Getenv("JOURNAL_STREAM") != "" {
		h, err := slogjournal.NewHandler(&slogjournal.Options{
			ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
				a.Key = strings.ToUpper(a.Key)
				return a
			},
		})
		if err == nil {
			return slog.New(h)
		}
	}
	return slog.New(slog.NewTextHandler(os.Stderr, nil))
}

func run(ctx context.Context, log *slog.Logger, opts options) error {
	st, err := store.New(opts.config, opts.state)
	if err != nil {
		return err
	}
	configText, err := st.LoadConfig()
	if err != nil {
		return err
	}
	if configText != nil {
		if _, err := config.Parse(configText); err != nil {
			return fmt.Errorf("%s: %w", opts.config, err)
		}
	}
	memory, err := st.LoadMemory()
	if err != nil {
		log.Warn("state file unreadable, starting without remembered profiles", "err", err)
	}

	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		return fmt.Errorf("system bus: %w", err)
	}
	defer conn.Close()
	// Owning our name is the single-instance lock: take it before touching
	// any hardware.
	if err := own(conn, api.Name); err != nil {
		return err
	}

	root := sysfs.Root(opts.root)
	profile := sysfs.Profile{Root: root, Log: log}
	eng, err := engine.New(engine.Options{
		Profile:    profile,
		Power:      &power.Source{Root: opts.root, Log: log},
		CPU:        sysfs.CPU{Root: root},
		Writer:     profile,
		Store:      st,
		ConfigText: configText,
		Memory:     memory,
		Logger:     log,
	})
	if err != nil {
		return err
	}
	auth := bus.Polkit{Conn: conn}
	apiFeed, mirrorFeed := eng.Feed(), eng.Feed()
	a, err := api.Export(conn, eng, auth, log)
	if err != nil {
		return err
	}
	m, err := mirror.Export(conn, eng, auth, log)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	errs := make(chan error, 3)
	for name, f := range map[string]func(context.Context) error{
		"engine": eng.Run,
		"api":    func(ctx context.Context) error { return a.Run(ctx, apiFeed) },
		"mirror": func(ctx context.Context) error { return m.Run(ctx, mirrorFeed) },
	} {
		wg.Go(func() {
			if err := f(ctx); err != nil {
				errs <- fmt.Errorf("%s: %w", name, err)
				cancel()
			}
		})
	}

	select {
	case <-eng.Ready():
		for _, name := range []string{mirror.Name, mirror.LegacyName} {
			if err := own(conn, name); err != nil {
				cancel()
				wg.Wait()
				return fmt.Errorf("%w (is power-profiles-daemon running? mask it)", err)
			}
		}
		log.Info("serving", "names", []string{api.Name, mirror.Name, mirror.LegacyName})
	case <-ctx.Done():
	}
	<-ctx.Done()
	wg.Wait()
	close(errs)
	return errors.Join(collect(errs)...)
}

func own(conn *dbus.Conn, name string) error {
	reply, err := conn.RequestName(name, dbus.NameFlagDoNotQueue)
	if err != nil {
		return fmt.Errorf("request %s: %w", name, err)
	}
	if reply != dbus.RequestNameReplyPrimaryOwner {
		return fmt.Errorf("bus name %s is already owned", name)
	}
	return nil
}

func collect(ch <-chan error) []error {
	var out []error
	for err := range ch {
		out = append(out, err)
	}
	return out
}
