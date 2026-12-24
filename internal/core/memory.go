// SPDX-License-Identifier: GPL-3.0-or-later

package core

import "fmt"

// Memory holds the profile last chosen manually on each source. It only holds
// profiles the source allows. The zero value remembers nothing.
type Memory struct{ bySource [len(Sources) + 1]Profile }

// Get returns the profile remembered for s.
func (m Memory) Get(s Source) (Profile, bool) {
	p := m.bySource[s]
	return p, p != 0
}

// With returns m remembering p for s. It fails if s never runs p.
func (m Memory) With(s Source, p Profile) (Memory, error) {
	if !s.valid() || !p.valid() {
		return m, fmt.Errorf("invalid source %d or profile %d", s, p)
	}
	if !s.Allows(p) {
		return m, fmt.Errorf("%s never runs %s", s, p)
	}
	m.bySource[s] = p
	return m, nil
}
