// SPDX-License-Identifier: GPL-3.0-or-later

package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/malinges/pwrd/internal/config"
	"github.com/malinges/pwrd/internal/core"
)

var (
	// ErrStaleRevision: ReplaceConfig's expected revision is not the current one.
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
)

// do runs cmd on the engine goroutine and waits for its result. It blocks
// until Ready, or until ctx is done.
func (e *Engine) do(ctx context.Context, cmd func(e *Engine) error) error {
	reply := make(chan error, 1)
	select {
	case e.cmds <- func(e *Engine) { reply <- cmd(e) }:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-reply:
		return err
	case <-ctx.Done():
		return ctx.Err()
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

// SetProfile makes p the manual selection: holds are released and the
// override cleared.
func (e *Engine) SetProfile(ctx context.Context, p core.Profile) error {
	return e.do(ctx, func(e *Engine) error {
		s, eff, err := e.s.SetProfile(p)
		if err != nil {
			return err
		}
		e.log.Info("profile set", "profile", p, "released_holds", len(eff.Released))
		e.s = s
		return e.commit(eff)
	})
}

// SetProfileUnlessCurrent is SetProfile, except that it does nothing when p
// is already the profile pwrd wants in the file. This is ppd's semantics for
// setting ActiveProfile, which keeps holds in that case.
func (e *Engine) SetProfileUnlessCurrent(ctx context.Context, p core.Profile) error {
	return e.do(ctx, func(e *Engine) error {
		if e.s.Desired().Profile == p {
			return nil
		}
		s, eff, err := e.s.SetProfile(p)
		if err != nil {
			return err
		}
		e.log.Info("profile set", "profile", p, "released_holds", len(eff.Released))
		e.s = s
		return e.commit(eff)
	})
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
		e.log.Info("override set", "override", fmt.Sprintf("%+v", p))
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

func (e *Engine) saveConfig(text []byte, cfg core.Config, rev *string) error {
	if err := e.opts.Store.SaveConfig(text); err != nil {
		return fmt.Errorf("%w: %w", ErrNotSaved, err)
	}
	e.configText, e.revision = text, revisionOf(text)
	*rev = e.revision
	e.log.Info("config replaced", "revision", e.revision)
	s, eff := e.s.ReplaceConfig(cfg)
	if cfg.BatteryAware != e.s.Config().BatteryAware {
		var rel core.Effects
		s, rel = s.ReleaseAllHolds()
		eff.Released = rel.Released
	}
	e.s = s
	return e.commit(eff)
}

// Status returns the current status.
func (e *Engine) Status(ctx context.Context) (Status, error) {
	var st Status
	err := e.do(ctx, func(e *Engine) error { st = e.status(); return nil })
	return st, err
}
