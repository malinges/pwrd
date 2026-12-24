// SPDX-License-Identifier: GPL-3.0-or-later

// Package statefile converts between state.toml text and the state pwrd
// learns at runtime (core.Memory). Like the config, it is decoded strictly.
package statefile

import (
	"bytes"
	"errors"
	"fmt"
	"strings"

	"github.com/pelletier/go-toml/v2"

	"github.com/malinges/pwrd/internal/core"
)

// Version is the state format version this package reads and writes.
const Version = 1

type file struct {
	Version    *int              `toml:"version"`
	Remembered map[string]string `toml:"remembered"`
}

// Parse decodes state.toml.
func Parse(text []byte) (core.Memory, error) {
	var f file
	dec := toml.NewDecoder(bytes.NewReader(text))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return core.Memory{}, err
	}
	if f.Version == nil {
		return core.Memory{}, errors.New("version: missing")
	}
	if *f.Version != Version {
		return core.Memory{}, fmt.Errorf("version %d: only version %d is supported", *f.Version, Version)
	}
	var m core.Memory
	for tierName, profileName := range f.Remembered {
		t, err := core.ParseTier(tierName)
		if err != nil {
			return core.Memory{}, fmt.Errorf("remembered: %w", err)
		}
		p, err := core.ParseProfile(profileName)
		if err != nil {
			return core.Memory{}, fmt.Errorf("remembered.%s: %w", tierName, err)
		}
		if m, err = m.With(t, p); err != nil {
			return core.Memory{}, fmt.Errorf("remembered.%s: %w", tierName, err)
		}
	}
	return m, nil
}

// Format renders m; Parse(Format(m)) equals m.
func Format(m core.Memory) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "# pwrd state, written by the daemon. Do not edit while pwrd runs.\nversion = %d\n\n[remembered]\n", Version)
	for _, t := range core.Tiers {
		if p, ok := m.Get(t); ok {
			fmt.Fprintf(&b, "%s = %q\n", t, p.String())
		}
	}
	return []byte(b.String())
}
