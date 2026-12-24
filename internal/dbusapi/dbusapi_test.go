// SPDX-License-Identifier: GPL-3.0-or-later

package dbusapi

import "testing"

func TestContractsParse(t *testing.T) {
	for _, name := range []string{Pwrd, UPower, Hadess} {
		if c := Contract(name); c.Name != name || len(c.Properties) == 0 {
			t.Errorf("%s: %+v", name, c)
		}
		n, err := Parse(NodeXML(name))
		if err != nil || len(n.Interfaces) != 4 {
			t.Errorf("%s node: %v, %d interfaces", name, err, len(n.Interfaces))
		}
	}
}
