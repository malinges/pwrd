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
	for sourceName, profileName := range f.Remembered {
		src, err := core.ParseSource(sourceName)
		if err != nil {
			return core.Memory{}, fmt.Errorf("remembered: %w", err)
		}
		p, err := core.ParseProfile(profileName)
		if err != nil {
			return core.Memory{}, fmt.Errorf("remembered.%s: %w", sourceName, err)
		}
		if m, err = m.With(src, p); err != nil {
			return core.Memory{}, fmt.Errorf("remembered.%s: %w", sourceName, err)
		}
	}
	return m, nil
}

// Format renders m; Parse(Format(m)) equals m.
func Format(m core.Memory) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "# pwrd state, written by the daemon. Do not edit while pwrd runs.\nversion = %d\n\n[remembered]\n", Version)
	for _, src := range core.Sources {
		if p, ok := m.Get(src); ok {
			fmt.Fprintf(&b, "%s = %q\n", src, p.String())
		}
	}
	return []byte(b.String())
}
