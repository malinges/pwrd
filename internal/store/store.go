// SPDX-License-Identifier: GPL-3.0-or-later

// Package store keeps pwrd's two files: the config (the user's intent) and
// the state (what the daemon learns), both written durably and atomically.
package store

import (
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/malinges/pwrd/internal/core"
	"github.com/malinges/pwrd/internal/statefile"
)

// Default paths, under ConfigurationDirectory= and StateDirectory=.
const (
	DefaultConfigPath = "/etc/pwrd/pwrd.toml"
	DefaultStatePath  = "/var/lib/pwrd/state.toml"
)

// Store implements engine.Store on two file paths.
type Store struct {
	ConfigPath string
	StatePath  string
	ops        fsOps
}

// New returns a Store and removes temp files a crash left behind.
func New(configPath, statePath string) (*Store, error) {
	s := &Store{ConfigPath: configPath, StatePath: statePath, ops: osOps{}}
	if err := errors.Join(removeStale(configPath), removeStale(statePath)); err != nil {
		return nil, fmt.Errorf("remove stale temp files: %w", err)
	}
	return s, nil
}

// LoadConfig returns the config file's content, or nil if there is none.
func (s *Store) LoadConfig() ([]byte, error) {
	b, err := os.ReadFile(s.ConfigPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return b, err
}

// LoadMemory returns the saved per-source memory, empty if there is none.
func (s *Store) LoadMemory() (core.Memory, error) {
	b, err := os.ReadFile(s.StatePath)
	if errors.Is(err, fs.ErrNotExist) {
		return core.Memory{}, nil
	}
	if err != nil {
		return core.Memory{}, err
	}
	m, err := statefile.Parse(b)
	if err != nil {
		return core.Memory{}, fmt.Errorf("%s: %w", s.StatePath, err)
	}
	return m, nil
}

// SaveConfig replaces the config file with text, as given.
func (s *Store) SaveConfig(text []byte) error {
	return writeFile(s.ops, s.ConfigPath, text, 0o644)
}

// SaveMemory replaces the state file.
func (s *Store) SaveMemory(m core.Memory) error {
	return writeFile(s.ops, s.StatePath, statefile.Format(m), 0o644)
}
