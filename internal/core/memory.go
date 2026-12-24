// SPDX-License-Identifier: GPL-3.0-or-later

package core

import "fmt"

// Memory holds the profile last chosen manually on each tier. It only holds
// profiles the tier allows. The zero value remembers nothing.
type Memory struct{ byTier [numTiers]Profile }

// Get returns the profile remembered for t.
func (m Memory) Get(t Tier) (Profile, bool) {
	p := m.byTier[t]
	return p, p != 0
}

// With returns m remembering p for t. It fails if t never runs p.
func (m Memory) With(t Tier, p Profile) (Memory, error) {
	if t >= numTiers || !p.valid() {
		return m, fmt.Errorf("invalid tier %d or profile %d", t, p)
	}
	if !t.allows(p) {
		return m, fmt.Errorf("%s never runs %s", t, p)
	}
	m.byTier[t] = p
	return m, nil
}
