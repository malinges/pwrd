// SPDX-License-Identifier: GPL-3.0-or-later

package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/malinges/pwrd/internal/config"
	"github.com/malinges/pwrd/internal/core"
)

var (
	// ErrStaleRevision: the config is not the one the change was based on.
	ErrStaleRevision = errors.New("config changed since it was read")
	// ErrInvalidConfig wraps config validation errors.
	ErrInvalidConfig = errors.New("invalid config")
	// ErrUnchanged: the setting already has the requested value.
	ErrUnchanged = errors.New("already set")
	// ErrNotApplied: the command was accepted and is kept in the state, but
	// applying it failed; it is retried with the rest of the state.
	ErrNotApplied = errors.New("accepted but not applied yet, retrying")
	// ErrNotSaved: saving the config failed, so nothing changed.
	ErrNotSaved = errors.New("config not saved")
	// ErrNotReady: the context ended before the first reading of the hardware.
	ErrNotReady = errors.New("no reading of the hardware yet, see pwrd's log")
	// ErrStopped: the engine has stopped.
	ErrStopped = errors.New("pwrd is stopping")
)

// do runs cmd on the engine goroutine and returns its result. It waits for
// the engine to take cmd until ctx is done; once taken, cmd runs to its end
// and do reports it, so a command either never runs or its result is known.
func (e *Engine) do(ctx context.Context, cmd func(e *Engine) error) error {
	reply := make(chan error, 1)
	select {
	case e.cmds <- func(e *Engine) { reply <- cmd(e) }:
		return <-reply
	case <-e.stopped:
		return ErrStopped
	case <-ctx.Done():
		select {
		case <-e.ready:
			return ctx.Err()
		default:
			return fmt.Errorf("%w: %w", ErrNotReady, ctx.Err())
		}
	}
}

// commit applies a state change made by a command and reports apply errors.
func (e *Engine) commit(eff core.Effects) error {
	e.effects(eff)
	if err := e.apply(); err != nil {
		return fmt.Errorf("%w: %w", ErrNotApplied, err)
	}
	return nil
}

// SetProfile makes p the manual selection, as c asked: holds are released
// and the override cleared.
func (e *Engine) SetProfile(ctx context.Context, p core.Profile, c core.Caller) error {
	return e.do(ctx, func(e *Engine) error { return e.setProfile(p, c) })
}

// SetProfileUnlessCurrent is SetProfile, except that it does nothing when p
// is already the profile pwrd wants in the file. This is ppd's semantics for
// setting ActiveProfile, which keeps holds in that case.
func (e *Engine) SetProfileUnlessCurrent(ctx context.Context, p core.Profile, c core.Caller) error {
	return e.do(ctx, func(e *Engine) error {
		if e.s.Desired().Profile == p {
			return nil
		}
		return e.setProfile(p, c)
	})
}

func (e *Engine) setProfile(p core.Profile, c core.Caller) error {
	s, eff, err := e.s.SetProfile(p, c)
	if err != nil {
		return err
	}
	e.log.Info("profile set", "profile", p, "interface", c.Interface, "client", c.Client,
		"released_holds", len(eff.Released))
	e.s = s
	return e.commit(eff)
}

// AddHold adds a hold and returns its cookie.
func (e *Engine) AddHold(ctx context.Context, h core.Hold) (core.Cookie, error) {
	var cookie core.Cookie
	err := e.do(ctx, func(e *Engine) error {
		s, c, err := e.s.AddHold(h)
		if err != nil {
			return err
		}
		e.log.Info("hold added", "cookie", c, "profile", h.Kind, "application", h.ApplicationID,
			"reason", h.Reason, "owner", h.Owner)
		e.s, cookie = s, c
		return e.commit(core.Effects{})
	})
	// On ErrNotApplied the hold exists, and the caller needs its cookie.
	return cookie, err
}

// ReleaseHold releases one hold.
func (e *Engine) ReleaseHold(ctx context.Context, c core.Cookie) error {
	return e.do(ctx, func(e *Engine) error {
		s, eff, err := e.s.ReleaseHold(c)
		if err != nil {
			return err
		}
		e.s = s
		return e.commit(eff)
	})
}

// ReleaseOwner releases every hold of a holder that vanished.
func (e *Engine) ReleaseOwner(ctx context.Context, owner string) error {
	return e.do(ctx, func(e *Engine) error {
		s, eff := e.s.ReleaseOwner(owner)
		if len(eff.Released) == 0 {
			return nil
		}
		e.s = s
		return e.commit(eff)
	})
}

// SetOverride sets temporary CPU settings.
func (e *Engine) SetOverride(ctx context.Context, p core.CPUPatch) error {
	return e.do(ctx, func(e *Engine) error {
		s, err := e.s.SetOverride(p)
		if err != nil {
			return err
		}
		e.log.Info("override set", "override", p.String())
		e.s = s
		return e.commit(core.Effects{})
	})
}

// ClearOverride removes the override.
func (e *Engine) ClearOverride(ctx context.Context) error {
	return e.do(ctx, func(e *Engine) error {
		e.s = e.s.ClearOverride()
		return e.commit(core.Effects{})
	})
}

// ReplaceConfig validates text, saves it verbatim and applies it, provided
// the current revision is expected. It returns the new revision.
func (e *Engine) ReplaceConfig(ctx context.Context, text []byte, expected string) (string, error) {
	var rev string
	err := e.do(ctx, func(e *Engine) error {
		if expected != e.revision {
			return ErrStaleRevision
		}
		cfg, err := config.Parse(text)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidConfig, err)
		}
		return e.saveConfig(text, cfg, &rev)
	})
	return rev, err
}

// SetBatteryAware changes battery_aware, saving the config in canonical
// form. As in ppd, changing it releases every hold.
func (e *Engine) SetBatteryAware(ctx context.Context, on bool) error {
	return e.do(ctx, func(e *Engine) error {
		cfg := e.s.Config()
		if cfg.BatteryAware == on {
			return ErrUnchanged
		}
		cfg.BatteryAware = on
		var rev string
		return e.saveConfig(config.Format(cfg), cfg, &rev)
	})
}

// saveConfig saves and applies a config, unless the file was edited by hand
// since pwrd loaded it: overwriting it would lose that edit.
func (e *Engine) saveConfig(text []byte, cfg core.Config, rev *string) error {
	onDisk, err := e.opts.Store.LoadConfig()
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNotSaved, err)
	}
	if !bytes.Equal(onDisk, e.configText) {
		return fmt.Errorf("%w: the file was edited outside pwrd; restart pwrd to load it", ErrStaleRevision)
	}
	saveErr := e.opts.Store.SaveConfig(text)
	if saveErr != nil && !errors.Is(saveErr, ErrNotDurable) {
		return fmt.Errorf("%w: %w", ErrNotSaved, saveErr)
	}
	// When it is only not durable, the file holds the new config: apply it,
	// as a restart would, and still report the failure.
	e.configText, e.revision = text, config.Revision(text)
	*rev = e.revision
	e.log.Info("config replaced", "revision", e.revision)
	s, eff := e.s.ReplaceConfig(cfg)
	if cfg.BatteryAware != e.s.Config().BatteryAware {
		var rel core.Effects
		s, rel = s.ReleaseAllHolds()
		eff.Released = rel.Released
	}
	e.s = s
	if err := e.commit(eff); err != nil {
		return err
	}
	return saveErr
}

// Status returns the current status.
func (e *Engine) Status(ctx context.Context) (Status, error) {
	var st Status
	err := e.do(ctx, func(e *Engine) error { st = e.status(); return nil })
	return st, err
}
