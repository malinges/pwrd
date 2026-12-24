// SPDX-License-Identifier: GPL-3.0-or-later

// Package statefile converts between state.toml text and the state pwrd
// learns at runtime (core.Memory). Like the config, it is decoded strictly.
package statefile

import (
	"fmt"
	"strings"

	"github.com/malinges/pwrd/internal/core"
	"github.com/malinges/pwrd/internal/tomlfile"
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
	if err := tomlfile.Decode(text, Version, &f); err != nil {
		return core.Memory{}, err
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
